package go2rtc

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
)

func newURLEncoder(s string) string { return url.QueryEscape(s) }

func errorsNew(msg string) error { return errors.New(msg) }

func randomString(n int) (string, error) {
	b := make([]byte, (n+1)/2)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := hex.EncodeToString(b)
	return s[:n], nil
}
