// Package code makes image codes: random letters followed by four random digits, for example
// kQmPwz4821. The letters leave out I, l and O so a code can be read aloud.
package code

import (
	"crypto/rand"
	"math/big"
	"regexp"
)

// Letters is the letter alphabet (48 characters).
const Letters = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// Digits is the digit alphabet.
const Digits = "0123456789"

// MinLetters is the smallest allowed letter count.
const MinLetters = 6

// Pattern matches any valid code, whatever its letter count.
var Pattern = regexp.MustCompile(`^[A-HJ-NP-Za-km-z]{6,32}[0-9]{4}$`)

// New returns a code with n letters (at least MinLetters) and four digits.
func New(n int) string {
	if n < MinLetters {
		n = MinLetters
	}
	b := make([]byte, 0, n+4)
	for i := 0; i < n; i++ {
		b = append(b, pick(Letters))
	}
	for i := 0; i < 4; i++ {
		b = append(b, pick(Digits))
	}
	return string(b)
}

func pick(alphabet string) byte {
	i, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
	if err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return alphabet[i.Int64()]
}
