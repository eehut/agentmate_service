package device

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
)

const (
	bleFragFirst byte = 0x80
	bleFragLast  byte = 0x40
	bleFragEnc   byte = 0x20
	bleFragSeq   byte = 0x1f

	maxBLEFrameBytes = 640
	bleGCMNonceBytes = 12
	bleGCMTagBytes   = 16
	bleCounterBytes  = 8
)

var (
	errBLEFrameTooLarge = errors.New("BLE frame exceeds maximum buffer size")
	errBLEBadSequence   = errors.New("BLE fragment sequence mismatch")
	errBLEReplay        = errors.New("BLE encrypted frame replay or out-of-order counter")
	errBLEUnencrypted   = errors.New("unencrypted BLE frame rejected in encrypted session")
)

type bleCipherState struct {
	mu        sync.Mutex
	enabled   bool
	txAEAD    cipher.AEAD
	rxAEAD    cipher.AEAD
	txPrefix  [4]byte
	rxPrefix  [4]byte
	txCounter uint64
	rxCounter uint64
	txSeq     byte
}

func newBLECipherState(isHost bool) *bleCipherState {
	s := &bleCipherState{}
	if isHost {
		copy(s.txPrefix[:], "H2D\x00")
		copy(s.rxPrefix[:], "D2H\x00")
	} else {
		copy(s.txPrefix[:], "D2H\x00")
		copy(s.rxPrefix[:], "H2D\x00")
	}
	return s
}

func (s *bleCipherState) enable(txKey, rxKey []byte) error {
	if len(txKey) != 16 || len(rxKey) != 16 {
		return errors.New("AES-128-GCM requires 16-byte keys")
	}
	txBlock, err := aes.NewCipher(txKey)
	if err != nil {
		return err
	}
	txAEAD, err := cipher.NewGCM(txBlock)
	if err != nil {
		return err
	}
	rxBlock, err := aes.NewCipher(rxKey)
	if err != nil {
		return err
	}
	rxAEAD, err := cipher.NewGCM(rxBlock)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.txAEAD = txAEAD
	s.rxAEAD = rxAEAD
	s.txCounter = 0
	s.rxCounter = 0
	s.enabled = true
	return nil
}

// packChunks encrypts (if enabled) and splits payload into GATT PDU chunks of at most maxChunkSize bytes.
func (s *bleCipherState) packChunks(plaintext []byte, maxChunkSize int) ([][]byte, error) {
	if maxChunkSize < 8 {
		maxChunkSize = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var frame []byte
	var encFlag byte
	if s.enabled {
		s.txCounter++
		if s.txCounter == 0 {
			return nil, errors.New("BLE frame counter exhausted")
		}
		var nonce [bleGCMNonceBytes]byte
		copy(nonce[0:4], s.txPrefix[:])
		binary.LittleEndian.PutUint64(nonce[4:12], s.txCounter)
		frame = make([]byte, bleCounterBytes, bleCounterBytes+len(plaintext)+bleGCMTagBytes)
		binary.LittleEndian.PutUint64(frame[0:8], s.txCounter)
		frame = s.txAEAD.Seal(frame, nonce[:], plaintext, []byte{bleFragEnc})
		encFlag = bleFragEnc
	} else {
		frame = append([]byte(nil), plaintext...)
	}
	if len(frame) == 0 || len(frame) > maxBLEFrameBytes {
		return nil, errBLEFrameTooLarge
	}

	dataCap := maxChunkSize - 1
	var chunks [][]byte
	for offset := 0; offset < len(frame); offset += dataCap {
		end := offset + dataCap
		if end > len(frame) {
			end = len(frame)
		}
		hdr := (s.txSeq & bleFragSeq) | encFlag
		s.txSeq = (s.txSeq + 1) & bleFragSeq
		if offset == 0 {
			hdr |= bleFragFirst
		}
		if end == len(frame) {
			hdr |= bleFragLast
		}
		chunk := make([]byte, 1+(end-offset))
		chunk[0] = hdr
		copy(chunk[1:], frame[offset:end])
		chunks = append(chunks, chunk)
	}
	return chunks, nil
}

func (s *bleCipherState) openFrame(encrypted bool, frame []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enabled && !encrypted {
		return nil, errBLEUnencrypted
	}
	if !encrypted {
		return append([]byte(nil), frame...), nil
	}
	if !s.enabled || s.rxAEAD == nil {
		return nil, errors.New("unexpected encrypted BLE frame before key activation")
	}
	if len(frame) < bleCounterBytes+bleGCMTagBytes {
		return nil, errors.New("truncated encrypted BLE frame")
	}
	counter := binary.LittleEndian.Uint64(frame[0:8])
	if counter <= s.rxCounter {
		return nil, errBLEReplay
	}
	var nonce [bleGCMNonceBytes]byte
	copy(nonce[0:4], s.rxPrefix[:])
	binary.LittleEndian.PutUint64(nonce[4:12], counter)
	plaintext, err := s.rxAEAD.Open(nil, nonce[:], frame[8:], []byte{bleFragEnc})
	if err != nil {
		return nil, fmt.Errorf("decrypt BLE frame: %w", err)
	}
	s.rxCounter = counter
	return plaintext, nil
}

type bleReassembler struct {
	buf       []byte
	active    bool
	encrypted bool
	nextSeq   byte
}

func (r *bleReassembler) reset() {
	r.buf = r.buf[:0]
	r.active = false
	r.encrypted = false
}

// feed processes one incoming GATT notification/write chunk. When a complete
// frame finishes, complete=true is returned with the reassembled frame bytes.
func (r *bleReassembler) feed(chunk []byte) (encrypted bool, frame []byte, complete bool, err error) {
	if len(chunk) < 2 {
		r.reset()
		return false, nil, false, errors.New("empty BLE chunk")
	}
	hdr := chunk[0]
	first := hdr&bleFragFirst != 0
	last := hdr&bleFragLast != 0
	enc := hdr&bleFragEnc != 0
	seq := hdr & bleFragSeq

	if first {
		r.buf = r.buf[:0]
		r.active = true
		r.encrypted = enc
		r.nextSeq = (seq + 1) & bleFragSeq
	} else {
		if !r.active || enc != r.encrypted || seq != r.nextSeq {
			r.reset()
			return false, nil, false, errBLEBadSequence
		}
		r.nextSeq = (seq + 1) & bleFragSeq
	}
	if len(r.buf)+len(chunk)-1 > maxBLEFrameBytes {
		r.reset()
		return false, nil, false, errBLEFrameTooLarge
	}
	r.buf = append(r.buf, chunk[1:]...)
	if last {
		out := append([]byte(nil), r.buf...)
		outEnc := r.encrypted
		r.reset()
		return outEnc, out, true, nil
	}
	return false, nil, false, nil
}
