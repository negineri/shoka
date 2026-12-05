// Package crypto は DB に保存する秘密情報 (SMB パスワード等) を AES-256-GCM で暗号化する。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
)

// Box は単一のマスター鍵による暗号化/復号を提供する。
type Box struct {
	aead cipher.AEAD
}

// New は 32 byte の鍵から Box を作る。
func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal は平文を暗号化する。aad には暗号文の用途を束縛する値 (例: ソース ID) を渡す。
// 出力は nonce || ciphertext。
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, aad), nil
}

// Open は Seal の出力を復号する。
func (b *Box) Open(sealed, aad []byte) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(sealed) < ns {
		return nil, errors.New("ciphertext too short")
	}
	return b.aead.Open(nil, sealed[:ns], sealed[ns:], aad)
}
