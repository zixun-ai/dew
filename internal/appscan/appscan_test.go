package appscan

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestParseXMLPlistDict(t *testing.T) {
	xmlData := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>com.example.demo</string>
	<key>CFBundleShortVersionString</key>
	<string>2.4.1</string>
	<key>CFBundleVersion</key>
	<string>241</string>
	<key>SUFeedURL</key>
	<string>https://example.com/appcast.xml</string>
	<key>NestedDict</key>
	<dict>
		<key>CFBundleIdentifier</key>
		<string>must.not.overwrite</string>
	</dict>
	<key>SUEnableAutomaticChecks</key>
	<true/>
</dict>
</plist>`)

	dict, err := parsePlistDict(xmlData)
	if err != nil {
		t.Fatalf("parsePlistDict: %v", err)
	}
	if got := strVal(dict["CFBundleIdentifier"]); got != "com.example.demo" {
		t.Fatalf("CFBundleIdentifier = %q, want com.example.demo", got)
	}
	if got := strVal(dict["SUFeedURL"]); got != "https://example.com/appcast.xml" {
		t.Fatalf("SUFeedURL = %q", got)
	}
	if got, ok := dict["SUEnableAutomaticChecks"].(bool); !ok || !got {
		t.Fatalf("SUEnableAutomaticChecks = %#v, want true", dict["SUEnableAutomaticChecks"])
	}
}

func TestParseBinaryPlistDict(t *testing.T) {
	// Construct a valid minimal bplist00 containing:
	// { "CFBundleIdentifier": "com.test.bin", "CFBundleVersion": "42" }
	var buf []byte
	buf = append(buf, []byte("bplist00")...)

	offsets := make([]byte, 5)
	// Object 0: dict with 2 entries: keys [1, 3], vals [2, 4]
	offsets[0] = byte(len(buf))
	buf = append(buf, 0xD2, 1, 3, 2, 4)

	writeASCII := func(s string) byte {
		off := byte(len(buf))
		if len(s) < 15 {
			buf = append(buf, 0x50|byte(len(s)))
		} else {
			buf = append(buf, 0x5F, 0x10, byte(len(s)))
		}
		buf = append(buf, []byte(s)...)
		return off
	}
	offsets[1] = writeASCII("CFBundleIdentifier")
	offsets[2] = writeASCII("com.test.bin")
	offsets[3] = writeASCII("CFBundleVersion")
	offsets[4] = writeASCII("42")

	offsetTableStart := uint64(len(buf))
	buf = append(buf, offsets...)

	trailer := make([]byte, 32)
	trailer[6] = 1 // offsetIntSize
	trailer[7] = 1 // objectRefSize
	binary.BigEndian.PutUint64(trailer[8:16], 5)
	binary.BigEndian.PutUint64(trailer[16:24], 0)
	binary.BigEndian.PutUint64(trailer[24:32], offsetTableStart)
	buf = append(buf, trailer...)

	dict, err := parsePlistDict(buf)
	if err != nil {
		t.Fatalf("parseBinaryPlistDict: %v", err)
	}
	if got := strVal(dict["CFBundleIdentifier"]); got != "com.test.bin" {
		t.Fatalf("CFBundleIdentifier = %q, want com.test.bin", got)
	}
	if got := strVal(dict["CFBundleVersion"]); got != "42" {
		t.Fatalf("CFBundleVersion = %q, want 42", got)
	}
}

func TestScanLocalFixtureApp(t *testing.T) {
	root := t.TempDir()
	contents := filepath.Join(root, "Demo.app", "Contents")
	if err := os.MkdirAll(filepath.Join(contents, "_MASReceipt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(contents, "_MASReceipt", "receipt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.demo.app</string>
<key>CFBundleShortVersionString</key><string>1.0.0</string>
<key>CFBundleVersion</key><string>100</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}

	apps := Scan([]string{root})
	if len(apps) != 1 {
		t.Fatalf("len(apps) = %d, want 1", len(apps))
	}
	if !apps[0].HasMASReceipt || apps[0].BundleID != "com.demo.app" || apps[0].ShortVersion != "1.0.0" {
		t.Fatalf("unexpected scanned app: %+v", apps[0])
	}
}

// A malformed bplist whose object count makes numObjects*offsetIntSize wrap around
// uint64 used to pass the offset-table bounds check and then panic reading past the
// end of the data, crashing the whole scan.
func TestParseBinaryPlistRejectsOverflowingCounts(t *testing.T) {
	data := make([]byte, 48)
	copy(data, "bplist00")
	trailer := data[16:]
	trailer[6], trailer[7] = 8, 1                      // offsetIntSize, objectRefSize
	binary.BigEndian.PutUint64(trailer[8:16], 1<<61+1) // numObjects: *8 wraps to 8
	binary.BigEndian.PutUint64(trailer[16:24], 1<<60)  // topObject
	binary.BigEndian.PutUint64(trailer[24:32], 8)      // offsetTable
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("malformed bplist panicked: %v", r)
		}
	}()
	if _, err := parsePlistDict(data); err == nil {
		t.Fatal("expected an error for an overflowing bplist")
	}
}
