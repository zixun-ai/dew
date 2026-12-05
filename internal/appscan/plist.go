package appscan

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"unicode/utf16"
)

func parsePlistDict(data []byte) (map[string]any, error) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte("bplist00")) {
		return parseBinaryPlistDict(data)
	}
	return parseXMLPlistDict(data)
}

func parseXMLPlistDict(data []byte) (map[string]any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	out := make(map[string]any)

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
			return out, nil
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
				if err := dec.DecodeElement(&curKey, &t); err != nil {
					return nil, err
				}
			case "string":
				var v string
				if err := dec.DecodeElement(&v, &t); err != nil {
					return nil, err
				}
				if curKey != "" {
					out[curKey], curKey = v, ""
				}
			case "integer":
				var v string
				if err := dec.DecodeElement(&v, &t); err != nil {
					return nil, err
				}
				if curKey != "" {
					v = strings.TrimSpace(v)
					if n, err := strconv.ParseInt(v, 10, 64); err == nil {
						out[curKey] = n
					} else {
						out[curKey] = v
					}
					curKey = ""
				}
			case "true", "false":
				_ = dec.Skip()
				if curKey != "" {
					out[curKey], curKey = t.Name.Local == "true", ""
				}
			default:
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				curKey = ""
			}
		}
	}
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
	tableBytes, ok := mulSize(r.numObjects, uint64(r.offsetIntSize))
	tableEnd := r.offsetTable + tableBytes
	if !ok || tableEnd < r.offsetTable || tableEnd > uint64(len(data)-32) {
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

	keysBytes, ok := mulSize(count, uint64(r.objectRefSize))
	valsStart := pos + keysBytes
	valsEnd := valsStart + keysBytes
	if !ok || valsStart < pos || valsEnd < valsStart || valsEnd > uint64(len(data)) {
		return nil, errors.New("bplist dict refs out of range")
	}

	out := make(map[string]any, count)
	for i := range count {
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
		if valObj, err := r.decodeScalar(valRef); err == nil && valObj != nil {
			out[keyStr] = valObj
		}
	}
	return out, nil
}

func (r *bplistReader) objectOffset(ref uint64) (uint64, error) {
	if ref >= r.numObjects {
		return 0, fmt.Errorf("bplist object ref %d >= %d", ref, r.numObjects)
	}
	return r.readUint(r.offsetTable+ref*uint64(r.offsetIntSize), r.offsetIntSize), nil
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
	hi, lo := marker>>4, marker&0x0F

	switch hi {
	case 0x0:
		if marker == 0x08 || marker == 0x09 {
			return marker == 0x09, nil
		}
		return nil, nil
	case 0x1:
		nBytes := uint64(1) << lo
		if off+1+nBytes > uint64(len(r.data)) || nBytes > 8 {
			return nil, errors.New("bplist int out of range")
		}
		return int64(r.readUint(off+1, int(nBytes))), nil
	case 0x2:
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
	case 0x5:
		count, pos, err := r.readCount(off+1, lo)
		if err != nil {
			return nil, err
		}
		if pos+count < pos || pos+count > uint64(len(r.data)) {
			return nil, errors.New("bplist ascii string out of range")
		}
		return string(r.data[pos : pos+count]), nil
	case 0x6:
		count, pos, err := r.readCount(off+1, lo)
		if err != nil {
			return nil, err
		}
		if n, ok := mulSize(count, 2); !ok || pos+n < pos || pos+n > uint64(len(r.data)) {
			return nil, errors.New("bplist utf16 string out of range")
		}
		u16 := make([]uint16, count)
		for i := range count {
			u16[i] = binary.BigEndian.Uint16(r.data[pos+i*2 : pos+i*2+2])
		}
		return string(utf16.Decode(u16)), nil
	default:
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
	for i := range size {
		v = (v << 8) | uint64(r.data[pos+uint64(i)])
	}
	return v
}

// mulSize multiplies two sizes read from the file, reporting false on uint64 overflow so
// a malformed count cannot wrap around a bounds check.
func mulSize(a, b uint64) (uint64, bool) {
	hi, lo := bits.Mul64(a, b)
	return lo, hi == 0
}

func validIntSize(n int) bool { return n == 1 || n == 2 || n == 4 || n == 8 }
