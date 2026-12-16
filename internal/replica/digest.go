package replica

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"math/bits"
	"os"
)

func stagedDigests(ctx context.Context, path string) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, streamBufBytes)
	head, err := r.Peek(sqliteHeaderLen)
	if err != nil {
		return "", "", err
	}
	size := int(binary.BigEndian.Uint16(head[16:18]))
	if size == 1 {
		size = maxSQLitePageSize
	}
	if string(head[:16]) != sqliteMagic || size < 512 || size&(size-1) != 0 {
		return "", "", errDigestMismatch
	}
	page := make([]byte, size)
	file := sha256.New()
	const domain = "ohya-state-v1"
	var term [len(domain) + 48]byte
	copy(term[:], domain)
	binary.BigEndian.PutUint64(term[len(domain):], uint64(size))
	var sum [32]byte
	for number := uint64(1); ; number++ {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		_, err := io.ReadFull(r, page)
		if err == io.EOF {
			break
		}
		if err == io.ErrUnexpectedEOF {
			return "", "", errDigestMismatch
		}
		if err != nil {
			return "", "", err
		}
		file.Write(page)
		if number == 1 {
			clear(page[24:28])
			clear(page[92:100])
		}
		hash := sha256.Sum256(page)
		binary.BigEndian.PutUint64(term[len(domain)+8:], number)
		copy(term[len(domain)+16:], hash[:])
		digest := sha256.Sum256(term[:])
		var carry uint64
		for i := 24; i >= 0; i -= 8 {
			v, c := bits.Add64(binary.BigEndian.Uint64(sum[i:]), binary.BigEndian.Uint64(digest[i:]), carry)
			binary.BigEndian.PutUint64(sum[i:], v)
			carry = c
		}
	}
	return hex.EncodeToString(file.Sum(nil)), hex.EncodeToString(sum[:]), nil
}
