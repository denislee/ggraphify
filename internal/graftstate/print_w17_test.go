package graftstate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// slowPrint is the general decode UnmarshalJSON falls back to, as the oracle.
func slowPrint(b []byte) (fpRecord, error) {
	var rec [3]printField
	if err := json.Unmarshal(b, &rec); err != nil {
		return fpRecord{}, err
	}
	p := fpRecord{whole: rec[2].set}
	if rec[0].isNum {
		p.size = int64(rec[0].num)
	}
	if rec[1].isNum {
		p.mtime = rec[1].num
	}
	if rec[2].isStr {
		p.digest = rec[2].str
	}
	return p, nil
}

// TestPrintFastPathParity pins W17: every record the hand parser accepts it
// reads exactly as the general decode does, and the odd shapes still decode.
func TestPrintFastPathParity(t *testing.T) {
	for _, rec := range []string{
		`[123, 1730000000123.456, "abc123"]`,
		`[0,0,""]`,
		` [ 42 , 1.5e3 , "d" ] `,
		`[-1, -2.25, "x"]`,
		`[12, 34]`,
		`[12, 34, null]`,
		`["12", 34, "d"]`,
		`[12, 34, "esc\"aped"]`,
		`[12, 34, "é"]`,
		`[12, 34, "d", "extra"]`,
		`[1e400, 1, "big"]`,
	} {
		want, werr := slowPrint([]byte(rec))
		var got fpRecord
		gerr := json.Unmarshal([]byte(rec), &got)
		if (werr == nil) != (gerr == nil) || got != want {
			t.Errorf("%s: got %+v (%v), want %+v (%v)", rec, got, gerr, want, werr)
		}
	}
}

func writeFingerprint(tb testing.TB, n int) string {
	var b strings.Builder
	b.WriteString(`{"version":2,"files":{`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`"src/pkg` + strconv.Itoa(i%40) + `/file` + strconv.Itoa(i) + `.go":[` +
			strconv.Itoa(1000+i) + `,1730000000` + strconv.Itoa(i%1000) + `.5,"` +
			strings.Repeat("ab", 32) + `"]`)
	}
	b.WriteString(`}}`)
	p := filepath.Join(tb.TempDir(), "fingerprint.x.json")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		tb.Fatal(err)
	}
	return p
}

func BenchmarkReadFingerprint(b *testing.B) {
	p := writeFingerprint(b, 2930)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := readFingerprint(p); !ok {
			b.Fatal("not read")
		}
	}
}
