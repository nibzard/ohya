package storeanalysis

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"strings"
)

func quotedText(text string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(text)
	return strings.TrimSuffix(b.String(), "\n")
}

func factor(raw, text string) string {
	if len(text) >= 64 && len(text) <= len(raw) {
		quoted := quotedText(text)
		if i := strings.Index(raw, quoted); i >= 0 {
			sum := sha256.Sum256([]byte(raw))
			head := binary.AppendUvarint(nil, uint64(i)+1)
			return string(append(head, sum[:]...)) + raw[:i] + raw[i+len(quoted):]
		}
	}
	return "\x00" + raw
}

func (r *blockReader) restore(data string, frame []byte) (string, error) {
	n, k := binary.Uvarint([]byte(data))
	if k <= 0 {
		return "", errBlock
	}
	if n == 0 {
		if len(data) <= k {
			return "", errBlock
		}
		return data[k:], nil
	}
	if len(data) < k+sha256.Size || n-1 > uint64(len(data)-k-sha256.Size) || len(frame) == 0 {
		return "", errBlock
	}
	body := data[k+sha256.Size:]
	text, err := r.decodeText(frame)
	if err != nil {
		return "", err
	}
	raw := body[:n-1] + quotedText(text) + body[n-1:]
	sum := sha256.Sum256([]byte(raw))
	if string(sum[:]) != data[k:k+sha256.Size] {
		return "", errBlock
	}
	return raw, nil
}
