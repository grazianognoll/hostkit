package actions

import (
	"crypto/rand"
	"crypto/sha512"
	"strings"
)

const cryptAlphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func hashSFTPPassword(password string) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	for i, value := range random {
		random[i] = cryptAlphabet[value&63]
	}
	return sha512Crypt(password, string(random[:])), nil
}

// SHA-512-CRYPT, using the standard 5,000 rounds and crypt's byte ordering.
func sha512Crypt(password, salt string) string {
	p, s := []byte(password), []byte(salt)
	h := sha512.New()
	h.Write(p)
	h.Write(s)
	h.Write(p)
	b := h.Sum(nil)
	h.Reset()
	h.Write(p)
	h.Write(s)
	for n := len(p); n > 0; n -= min(n, len(b)) {
		h.Write(b[:min(n, len(b))])
	}
	for n := len(p); n > 0; n >>= 1 {
		if n&1 != 0 {
			h.Write(b)
		} else {
			h.Write(p)
		}
	}
	digest := h.Sum(nil)
	h.Reset()
	for range len(p) {
		h.Write(p)
	}
	repeat := func(block []byte, length int) []byte {
		result := make([]byte, length)
		for i := range result {
			result[i] = block[i%len(block)]
		}
		return result
	}
	pSeq := repeat(h.Sum(nil), len(p))
	h.Reset()
	for range 16 + int(digest[0]) {
		h.Write(s)
	}
	sSeq := repeat(h.Sum(nil), len(s))
	for n := range 5000 {
		h.Reset()
		if n&1 != 0 {
			h.Write(pSeq)
		} else {
			h.Write(digest)
		}
		if n%3 != 0 {
			h.Write(sSeq)
		}
		if n%7 != 0 {
			h.Write(pSeq)
		}
		if n&1 != 0 {
			h.Write(digest)
		} else {
			h.Write(pSeq)
		}
		digest = h.Sum(digest[:0])
	}
	var out strings.Builder
	out.WriteString("$6$" + salt + "$")
	encode := func(a, b, c byte, count int) {
		value := uint32(a)<<16 | uint32(b)<<8 | uint32(c)
		for range count {
			out.WriteByte(cryptAlphabet[value&63])
			value >>= 6
		}
	}
	for i := range 21 {
		start := (i * 22) % 63
		encode(digest[start], digest[(start+21)%63], digest[(start+42)%63], 4)
	}
	encode(0, 0, digest[63], 2)
	return out.String()
}
