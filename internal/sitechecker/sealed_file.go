package sitechecker

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/scrypt"
)

// A copy of the data holds the token of the Telegram bot and the addresses of
// the clients, so it never leaves the program in the open.
//
// The file begins with sealedMagic, one byte with the cost of the password, and
// a random salt. Blocks of 64 KiB follow, each sealed with AES-256-GCM. The
// nonce is the number of the block and a mark on the last one, so that nobody
// can swap blocks or cut the end off unnoticed.
const (
	sealedMagic    = "Site Checker copy 1\n"
	sealedSaltSize = 16
	sealedBlock    = 64 * 1024

	// Each guess of a password takes 128 MB of memory and a good part of a second.
	sealedCost = 17
	// A stranger's file must not ask for more memory than the computer has.
	sealedHighestCost = 20

	minCopyPasswordLength = 8
)

var (
	errNotACopy      = errors.New("this file is not a copy of Site Checker")
	errWrongPassword = errors.New("the password does not open this copy")
	errDamagedCopy   = errors.New("the copy is damaged or not complete")
)

func sealingKey(password string, header []byte) (cipher.AEAD, error) {
	cost, salt := header[len(sealedMagic)], header[len(sealedMagic)+1:]
	// A pasted password often brings a space with it.
	key, err := scrypt.Key([]byte(strings.TrimSpace(password)), salt, 1<<cost, 8, 1, 32)
	if err != nil {
		return nil, fmt.Errorf("prepare the password: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealedNonce(number uint64, last bool) []byte {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[3:], number)
	if last {
		nonce[11] = 1
	}
	return nonce
}

type sealedWriter struct {
	to     io.Writer
	aead   cipher.AEAD
	header []byte
	block  []byte
	number uint64
}

func newSealedWriter(to io.Writer, password string, cost byte) (*sealedWriter, error) {
	salt := make([]byte, sealedSaltSize)
	_, _ = rand.Read(salt) // never fails
	header := append(append([]byte(sealedMagic), cost), salt...)
	aead, err := sealingKey(password, header)
	if err != nil {
		return nil, err
	}
	if _, err := to.Write(header); err != nil {
		return nil, err
	}
	return &sealedWriter{to: to, aead: aead, header: header, block: make([]byte, 0, sealedBlock)}, nil
}

func (w *sealedWriter) Write(content []byte) (int, error) {
	written := 0
	for len(content) > 0 {
		// A full block waits until it is clear whether it is the last one.
		if len(w.block) == sealedBlock {
			if err := w.seal(false); err != nil {
				return written, err
			}
		}
		part := min(len(content), sealedBlock-len(w.block))
		w.block = append(w.block, content[:part]...)
		content = content[part:]
		written += part
	}
	return written, nil
}

// Close seals the last block. Without it the file is not complete.
func (w *sealedWriter) Close() error {
	return w.seal(true)
}

func (w *sealedWriter) seal(last bool) error {
	_, err := w.to.Write(w.aead.Seal(nil, sealedNonce(w.number, last), w.block, w.header))
	w.block = w.block[:0]
	w.number++
	return err
}

type sealedReader struct {
	from   *bufio.Reader
	aead   cipher.AEAD
	header []byte
	block  []byte
	left   []byte
	number uint64
	ended  bool
}

func newSealedReader(from io.Reader, password string) (*sealedReader, error) {
	header := make([]byte, len(sealedMagic)+1+sealedSaltSize)
	if _, err := io.ReadFull(from, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errNotACopy
		}
		return nil, err
	}
	if string(header[:len(sealedMagic)]) != sealedMagic {
		return nil, errNotACopy
	}
	if cost := header[len(sealedMagic)]; cost < 1 || cost > sealedHighestCost {
		return nil, errDamagedCopy
	}
	aead, err := sealingKey(password, header)
	if err != nil {
		return nil, err
	}
	block := make([]byte, sealedBlock+aead.Overhead())
	return &sealedReader{from: bufio.NewReaderSize(from, len(block)), aead: aead, header: header, block: block}, nil
}

func (r *sealedReader) Read(content []byte) (int, error) {
	for len(r.left) == 0 {
		if r.ended {
			return 0, io.EOF
		}
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	size := copy(content, r.left)
	r.left = r.left[size:]
	return size, nil
}

func (r *sealedReader) open() error {
	size, err := io.ReadFull(r.from, r.block)
	switch {
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		r.ended = true
	case err != nil:
		return err
	default:
		_, err := r.from.Peek(1)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		r.ended = err != nil
	}
	r.left, err = r.aead.Open(r.block[:0], sealedNonce(r.number, r.ended), r.block[:size], r.header)
	if err != nil {
		if r.number == 0 {
			return errWrongPassword
		}
		return errDamagedCopy
	}
	r.number++
	return nil
}
