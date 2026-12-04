package appscan

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// parsePlistDict decodes the top-level dictionary of a macOS Info.plist
// in either binary ("bplist00") or XML format without external dependencies.
func parsePlistDict(data []byte) (map[string]any, error) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte("bplist00")) {
		return parseBinaryPlistDict(data)
	}
	return parseXMLPlistDict(data)
}

func parseXMLPlistDict(data []byte) (map[string]any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	out := make(map[string]any)

	// Seek first <dict> under <plist>.
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("xml plist seek dict: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			break
		}
	}

	var curKey string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xml plist read: %w", err)
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return out, nil
			}
		case xml.StartElement:
			switch t.Name.Local {
			case "key":
				var k string
				if err := dec.DecodeElement(&k, &t); err != nil {
					return nil, err
				}
				curKey = k
			case "string":
				var v string
				if err := dec.DecodeElement(&v, &t); err != nil {
					return nil, err
				}
				if curKey != "" {
					out[curKey] = v
					curKey = ""
				}
			case "integer":
				var v string
				if err := dec.DecodeElement(&v, &t); err != nil {
					return nil, err
				}
				if curKey != "" {
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
						out[curKey] = n
					} else {
						out[curKey] = strings.TrimSpace(v)
					}
					curKey = ""
				}
			case "true":
				_ = dec.Skip()
				if curKey != "" {
					out[curKey] = true
					curKey = ""
				}
			case "false":
				_ = dec.Skip()
				if curKey != "" {
					out[curKey] = false
					curKey = ""
				}
			default:
				// Skip nested <dict>, <array>, <data>, <date>, <real>, etc.
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				curKey = ""
			}
		}
	}
	return out, nil
}

type bplistReader struct {
	data          []byte
	offsetIntSize int
	objectRefSize int
	numObjects    uint64
	topObject     uint64
	offsetTable   uint64
}

func parseBinaryPlistDict(data []byte) (map[string]any, error) {
	if len(data) < 40 {
		return nil, errors.New("bplist too short")
	}
	trailer := data[len(data)-32:]
	r := &bplistReader{
		data:          data,
		offsetIntSize: int(trailer[6]),
		objectRefSize: int(trailer[7]),
		numObjects:    binary.BigEndian.Uint64(trailer[8:16]),
		topObject:     binary.BigEndian.Uint64(trailer[16:24]),
		offsetTable:   binary.BigEndian.Uint64(trailer[24:32]),
	}
	if !validIntSize(r.offsetIntSize) || !validIntSize(r.objectRefSize) {
		return nil, fmt.Errorf("invalid bplist sizes: offset=%d ref=%d", r.offsetIntSize, r.objectRefSize)
	}
	if r.numObjects == 0 || r.topObject >= r.numObjects {
		return nil, errors.New("invalid bplist object bounds")
	}
	tableEnd := r.offsetTable + r.numObjects*uint64(r.offsetIntSize)
	if tableEnd < r.offsetTable || tableEnd > uint64(len(data)-32) {
		return nil, errors.New("bplist offset table out of range")
	}

	topOff, err := r.objectOffset(r.topObject)
	if err != nil {
		return nil, err
	}
	if topOff >= uint64(len(data)) {
		return nil, errors.New("bplist top object out of range")
	}

	marker := data[topOff]
	if marker>>4 != 0x0D {
		return nil, fmt.Errorf("bplist top object is not dict (marker 0x%02x)", marker)
	}
	count, pos, err := r.readCount(topOff+1, marker&0x0F)
	if err != nil {
		return nil, err
	}

	keysBytes := count * uint64(r.objectRefSize)
	valsStart := pos + keysBytes
	valsEnd := valsStart + keysBytes
	if valsEnd < pos || valsEnd > uint64(len(data)) {
		return nil, errors.New("bplist dict refs out of range")
	}

	out := make(map[string]any, count)
	for i := uint64(0); i < count; i++ {
		keyRef := r.readUint(pos+i*uint64(r.objectRefSize), r.objectRefSize)
		valRef := r.readUint(valsStart+i*uint64(r.objectRefSize), r.objectRefSize)

		keyObj, err := r.decodeScalar(keyRef)
		if err != nil {
			continue
		}
		keyStr, ok := keyObj.(string)
		if !ok {
			continue
		}
		valObj, err := r.decodeScalar(valRef)
		if err != nil {
			continue
		}
		if valObj != nil {
			out[keyStr] = valObj
		}
	}
	return out, nil
}

func (r *bplistReader) objectOffset(ref uint64) (uint64, error) {
	if ref >= r.numObjects {
		return 0, fmt.Errorf("bplist object ref %d >= %d", ref, r.numObjects)
	}
	pos := r.offsetTable + ref*uint64(r.offsetIntSize)
	return r.readUint(pos, r.offsetIntSize), nil
}

func (r *bplistReader) decodeScalar(ref uint64) (any, error) {
	off, err := r.objectOffset(ref)
	if err != nil {
		return nil, err
	}
	if off >= uint64(len(r.data)) {
		return nil, errors.New("bplist object offset out of range")
	}
	marker := r.data[off]
	hi := marker >> 4
	lo := marker & 0x0F

	switch hi {
	case 0x0:
		switch marker {
		case 0x08:
			return false, nil
		case 0x09:
			return true, nil
		default:
			return nil, nil
		}
	case 0x1: // integer
		nBytes := uint64(1) << lo
		if off+1+nBytes > uint64(len(r.data)) || nBytes > 8 {
			return nil, errors.New("bplist int out of range")
		}
		v := r.readUint(off+1, int(nBytes))
		return int64(v), nil
	case 0x2: // real
		nBytes := uint64(1) << lo
		if off+1+nBytes > uint64(len(r.data)) {
			return nil, errors.New("bplist real out of range")
		}
		if nBytes == 4 {
			return float64(math.Float32frombits(binary.BigEndian.Uint32(r.data[off+1 : off+5]))), nil
		}
		if nBytes == 8 {
			return math.Float64frombits(binary.BigEndian.Uint64(r.data[off+1 : off+9])), nil
		}
		return nil, nil
	case 0x5: // ASCII / UTF-8 string
		count, pos, err := r.readCount(off+1, lo)
		if err != nil {
			return nil, err
		}
		if pos+count > uint64(len(r.data)) {
			return nil, errors.New("bplist ascii string out of range")
		}
		return string(r.data[pos : pos+count]), nil
	case 0x6: // UTF-16BE string
		count, pos, err := r.readCount(off+1, lo)
		if err != nil {
			return nil, err
		}
		byteLen := count * 2
		if pos+byteLen > uint64(len(r.data)) {
			return nil, errors.New("bplist utf16 string out of range")
		}
		u16 := make([]uint16, count)
		for i := uint64(0); i < count; i++ {
			u16[i] = binary.BigEndian.Uint16(r.data[pos+i*2 : pos+i*2+2])
		}
		return string(utf16.Decode(u16)), nil
	default:
		// Complex nested types (arrays, dicts, data) are not needed for Info.plist top-level fields.
		return nil, nil
	}
}

func (r *bplistReader) readCount(pos uint64, lo byte) (uint64, uint64, error) {
	if lo != 0x0F {
		return uint64(lo), pos, nil
	}
	if pos >= uint64(len(r.data)) {
		return 0, 0, errors.New("bplist extended count out of range")
	}
	intMarker := r.data[pos]
	if intMarker>>4 != 0x1 {
		return 0, 0, fmt.Errorf("expected bplist int count marker, got 0x%02x", intMarker)
	}
	nBytes := uint64(1) << (intMarker & 0x0F)
	if nBytes > 8 || pos+1+nBytes > uint64(len(r.data)) {
		return 0, 0, errors.New("bplist extended count bytes out of range")
	}
	return r.readUint(pos+1, int(nBytes)), pos + 1 + nBytes, nil
}

func (r *bplistReader) readUint(pos uint64, size int) uint64 {
	var v uint64
	for i := 0; i < size; i++ {
		v = (v << 8) | uint64(r.data[pos+uint64(i)])
	}
	return v
}

func validIntSize(n int) bool {
	return n == 1 || n == 2 || n == 4 || n == 8
}
