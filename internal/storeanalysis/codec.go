package storeanalysis

import (
	"bytes"
	"encoding/binary"
	"errors"
)

func field(dst, v []byte) []byte {
	return append(binary.AppendUvarint(dst, uint64(len(v))), v...)
}

func delta(base, raw []byte) ([]byte, int) {
	const width = 32
	slots := make(map[[width]byte]int, len(base)/width)
	for i := 0; i+width <= len(base); i += width {
		slots[[width]byte(base[i:])] = i
	}
	var out []byte
	copied, last := 0, 0
	for i := 0; i+width <= len(raw); {
		pos, ok := slots[[width]byte(raw[i:])]
		if !ok {
			i++
			continue
		}
		n := width
		for pos+n < len(base) && i+n < len(raw) && base[pos+n] == raw[i+n] {
			n++
		}
		out = field(out, raw[last:i])
		out = binary.AppendUvarint(out, uint64(pos))
		out = binary.AppendUvarint(out, uint64(n))
		copied += n
		i += n
		last = i
	}
	return field(out, raw[last:]), copied
}

func checkDelta(base, raw, encoded []byte) bool {
	for len(encoded) > 0 {
		n, k := binary.Uvarint(encoded)
		if k <= 0 || n > uint64(len(encoded)-k) || n > uint64(len(raw)) {
			return false
		}
		encoded = encoded[k:]
		if !bytes.Equal(encoded[:n], raw[:n]) {
			return false
		}
		encoded = encoded[n:]
		raw = raw[n:]
		if len(encoded) == 0 {
			return len(raw) == 0
		}
		pos, k := binary.Uvarint(encoded)
		if k <= 0 || pos > uint64(len(base)) {
			return false
		}
		encoded = encoded[k:]
		size, k := binary.Uvarint(encoded)
		if k <= 0 || size > uint64(len(base))-pos || size > uint64(len(raw)) || !bytes.Equal(base[pos:pos+size], raw[:size]) {
			return false
		}
		raw = raw[size:]
		encoded = encoded[k:]
	}
	return false
}

type templates map[string]uint64

func (t templates) encode(dst, raw []byte) ([]byte, error) {
	var shape, values []byte
	for i := 0; i < len(raw); {
		start := i
		switch raw[i] {
		case '"':
			i++
			for i < len(raw) && raw[i] != '"' {
				if raw[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(raw) {
				return nil, errors.New("unterminated string")
			}
			i++
			if i < len(raw) && raw[i] == ':' {
				shape = append(shape, raw[start:i]...)
				continue
			}
		case '{', '}', ':', ',', '[', ']', ' ', '\t', '\r', '\n':
			shape = append(shape, raw[i])
			i++
			continue
		default:
			for i < len(raw) && !bytes.ContainsRune([]byte(",]} \n\t\r"), rune(raw[i])) {
				i++
			}
		}
		shape = append(shape, 0)
		values = field(values, raw[start:i])
	}
	id, ok := t[string(shape)]
	if !ok {
		id = uint64(len(t) + 1)
		t[string(shape)] = id
		dst = field(binary.AppendUvarint(dst, 0), shape)
	} else {
		dst = binary.AppendUvarint(dst, id)
	}
	return append(dst, values...), nil
}

func checkTemplates(encoded, originals []byte) bool {
	var shapes [][]byte
	readInt := func(src *[]byte) (uint64, bool) {
		v, n := binary.Uvarint(*src)
		if n <= 0 {
			return 0, false
		}
		*src = (*src)[n:]
		return v, true
	}
	readField := func(src *[]byte) ([]byte, bool) {
		size, ok := readInt(src)
		if !ok || size > uint64(len(*src)) {
			return nil, false
		}
		v := (*src)[:size]
		*src = (*src)[size:]
		return v, true
	}
	for len(originals) > 0 {
		raw, ok := readField(&originals)
		if !ok {
			return false
		}
		id, ok := readInt(&encoded)
		if !ok || id > uint64(len(shapes)) {
			return false
		}
		if id == 0 {
			shape, ok := readField(&encoded)
			if !ok {
				return false
			}
			shapes = append(shapes, shape)
			id = uint64(len(shapes))
		}
		for _, b := range shapes[id-1] {
			if b != 0 {
				if len(raw) == 0 || raw[0] != b {
					return false
				}
				raw = raw[1:]
				continue
			}
			v, ok := readField(&encoded)
			if !ok || !bytes.HasPrefix(raw, v) {
				return false
			}
			raw = raw[len(v):]
		}
		if len(raw) != 0 {
			return false
		}
	}
	return len(encoded) == 0
}
