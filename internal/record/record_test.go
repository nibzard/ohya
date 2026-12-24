package record

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestScanStopsAtTheFirstBadRecord(t *testing.T) {
	const good = `{"a":1}` + "\n"
	for _, tc := range []struct {
		name     string
		data     string
		limit    int64
		accepted int
		reason   string
		tooLarge bool
	}{
		{"complete records", good + good, 0, 2, "", false},
		{"incomplete tail waits", good + `{"a"`, 0, 1, "", false},
		{"record at the limit passes", good, 7, 1, "", false},
		{"record above the limit", good + `{"a":12}` + "\n", 7, 1, "record exceeds the 7-byte record size limit", true},
		{"incomplete tail above the limit", good + `{"a":123`, 7, 1, "incomplete record already exceeds the 7-byte record size limit", true},
		{"empty line", good + "\n", 0, 1, "record is not valid JSON", false},
		{"null", good + "null\n", 0, 1, "record is not a JSON object", false},
		{"array", good + "[]\n", 0, 1, "record is not a JSON object", false},
		{"trailing content", good + "{} {}\n", 0, 1, "record has content after the JSON object", false},
		{"invalid UTF-8", good + "{\"a\":\"\xff\"}\n", 0, 1, "record is not valid UTF-8", false},
		{"refused by the parser", good + `{"refuse":true}` + "\n" + good, 0, 1, "refused", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const base = 100
			var lines []Line
			cursor, err := Scan("test", []byte(tc.data), base, tc.limit, func(l Line) error {
				if _, refuse := l.Object["refuse"]; refuse {
					return errors.New("refused")
				}
				lines = append(lines, l)
				return nil
			})
			wantCursor := int64(base + tc.accepted*len(good))
			if cursor != wantCursor || len(lines) != tc.accepted {
				t.Fatalf("cursor %d with %d records, want %d with %d", cursor, len(lines), wantCursor, tc.accepted)
			}
			for i, l := range lines {
				start := int64(base + i*len(good))
				if l.Offset != start || l.End != start+int64(len(good)) || l.Raw+"\n" != good {
					t.Errorf("record %d = %+v", i, l)
				}
			}
			var stop *ParseError
			if tc.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.As(err, &stop) || stop.Offset != wantCursor || stop.Reason != tc.reason || stop.RecordTooLarge != tc.tooLarge {
				t.Fatalf("stop = %+v, want %q at %d", err, tc.reason, wantCursor)
			}
		})
	}
}

func TestInt64IsZeroWhenTheNumberDoesNotFit(t *testing.T) {
	m := map[string]any{"big": json.Number("9223372036854775808"), "fraction": json.Number("1.5"), "ok": json.Number("-3")}
	for _, key := range []string{"big", "fraction", "absent"} {
		if v, ok := Int64(m, key); v != 0 || ok {
			t.Errorf("Int64(%s) = %d, %v", key, v, ok)
		}
	}
	if v, ok := Int64(m, "ok"); v != -3 || !ok {
		t.Errorf("Int64(ok) = %d, %v", v, ok)
	}
}
