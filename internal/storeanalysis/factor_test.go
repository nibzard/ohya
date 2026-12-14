package storeanalysis

import (
	"strings"
	"testing"
)

func TestFactorOriginal(t *testing.T) {
	l := layout{size: 64 << 10, split: true, factored: true}
	enc, err := l.encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	r, err := newReader(false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.decoder.Close()
	text := strings.Repeat("x\n\"<&>\\世界", 20)
	quoted := quotedText(text)
	frame := enc.EncodeAll([]byte(text), nil)
	for _, raw := range []string{quoted, "{ \"msg\" : " + quoted + ", \"again\":" + quoted + " }\r\n"} {
		data := factor(raw, text)
		if data[0] == 0 || len(data) >= len(raw) {
			t.Fatal("expected a smaller record")
		}
		got, err := r.restore(data, frame)
		if err != nil || got != raw {
			t.Fatal("changed original", err)
		}
		for _, wrong := range [][]byte{nil, {0xff}, enc.EncodeAll([]byte(text+"!"), nil)} {
			if _, err := r.restore(data, wrong); err == nil {
				t.Fatal("accepted mismatched text")
			}
		}
	}
	for _, raw := range []string{strings.ReplaceAll(quoted, "<", `\u003c`), `{"text":"short"}`, "\x00"} {
		got, err := r.restore(factor(raw, text), nil)
		if err != nil || got != raw {
			t.Fatal("changed fallback", err)
		}
	}
}

func FuzzFactorOriginal(f *testing.F) {
	f.Add("before", "after", strings.Repeat("abc", 40))
	f.Add("", "", "")
	enc, err := (layout{size: 64 << 10}).encoder()
	if err != nil {
		f.Fatal(err)
	}
	defer enc.Close()
	r, err := newReader(false, nil)
	if err != nil {
		f.Fatal(err)
	}
	defer r.decoder.Close()
	f.Fuzz(func(t *testing.T, prefix, suffix, text string) {
		if len(prefix)+len(suffix)+len(text) > 65536 {
			return
		}
		raw := prefix + quotedText(text) + suffix
		frame := enc.EncodeAll([]byte(text), nil)
		got, err := r.restore(factor(raw, text), frame)
		if err != nil || got != raw {
			t.Fatal("round trip failed", err)
		}
		_, _ = r.restore(prefix, frame)
	})
}
