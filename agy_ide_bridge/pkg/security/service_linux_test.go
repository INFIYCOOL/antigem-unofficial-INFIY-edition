//go:build linux && !android

package security

import (
	"os"
	"path/filepath"
	"testing"
)

func TestServiceCredentialProtection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	token, err := ServiceToken()
	if err != nil || len(token) != TokenLen {
		t.Fatal("token generation")
	}
	p := getTokenFilePath()
	if got := ResolveToken(""); got != token {
		t.Fatal("local credential changed")
	}
	if os.Chmod(p, 0644) != nil {
		t.Fatal("fixture")
	}
	if _, err = ServiceToken(); err == nil {
		t.Fatal("exposed token accepted")
	}
	if os.Chmod(p, 0600) != nil || os.WriteFile(p, []byte("damaged"), 0600) != nil {
		t.Fatal("fixture")
	}
	if _, err = ServiceToken(); err == nil {
		t.Fatal("damaged token accepted")
	}
	if b, _ := os.ReadFile(p); string(b) != "damaged" {
		t.Fatal("damaged token overwritten")
	}
	target := filepath.Join(home, "other")
	if os.Rename(p, target) != nil || os.Symlink(target, p) != nil {
		t.Fatal("fixture")
	}
	if _, err = ServiceToken(); err == nil {
		t.Fatal("credential symlink")
	}
}
