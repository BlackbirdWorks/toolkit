package drivercheck

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func FuzzParseLockfile(f *testing.F) {
	f.Add(uint8(0), []byte("module example.com/d\nrequire example.com/sdk v1.2.3\n"))
	f.Add(uint8(1), []byte(`{"packages":{"":{"version":"1.0.0"},"node_modules/pkg":{"version":"2.3.4"}}}`))
	f.Add(uint8(2), []byte("pkg==0.3.0 \\\n    --hash=sha256:abc\nother==1.0.0\n"))
	f.Add(
		uint8(3),
		[]byte(
			`<project><dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency></dependencies></project>`,
		),
	)
	f.Add(uint8(4), []byte(`{"dependencies":{"net11.0":{"OpenFeature":{"resolved":"2.14.2"}}}}`))
	f.Add(uint8(5), []byte("unknown"))

	drivers := []string{"go", "js", "python", "java", "dotnet"}
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		driver := drivers[int(which)%len(drivers)]
		p := filepath.Join(t.TempDir(), "lock")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = ParseLockfile(driver, p)
	})
}

func FuzzExtractContextJSON(f *testing.F) {
	f.Add([]byte(`{"context":{"targetingKey":"alice","n":42}}`))
	f.Add([]byte(`{"evaluationContext":{"targetingKey":"bob"}}`))
	f.Add([]byte(`{"user":{"key":"u1","custom":{"tier":"vip"}}}`))
	f.Add([]byte(`{"user":{"key":"u1","custom":null}}`))
	f.Add([]byte(`{"context":null}`))
	f.Add([]byte(`{not json`))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, raw []byte) {
		out := extractContextJSON(raw)
		if len(out) == 0 {
			return
		}
		if !json.Valid(out) {
			t.Fatalf("extractContextJSON produced invalid JSON %q from %q", string(out), string(raw))
		}
	})
}

func FuzzReadWSFrame(f *testing.F) {
	f.Add([]byte{0x89, 0x80, 0x00, 0x00, 0x00, 0x00})
	f.Add([]byte{0x88, 0x00})
	f.Add([]byte{0x81, 0x05, 'h', 'e', 'l', 'l', 'o'})
	ext := make([]byte, 4+130)
	ext[0], ext[1] = 0x81, 126
	binary.BigEndian.PutUint16(ext[2:4], 130)
	f.Add(ext)
	f.Add([]byte{0x81, 127, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})

	f.Fuzz(func(t *testing.T, raw []byte) {
		opcode, payload, err := readWSFrame(bytes.NewReader(raw))
		if err != nil {
			return
		}
		if opcode > 0x0f {
			t.Fatalf("invalid opcode %d", opcode)
		}
		if len(payload) > 64*1024 {
			t.Fatalf("payload exceeded frame cap: %d", len(payload))
		}
	})
}
