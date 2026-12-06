package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

func init() {
	_ = i18n.Load(os.DirFS("../../frontend/lang"))
	i18n.Set("en")
}

func TestCryptoRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secret.key")
	c, err := LoadCrypto(file)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := c.Encrypt("secret ✓")
	if err != nil || !strings.HasPrefix(sealed, "v1:") {
		t.Fatalf("encrypt: %q %v", sealed, err)
	}
	again, err := LoadCrypto(file) // the key written on first use is read back
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := again.Decrypt(sealed); err != nil || plain != "secret ✓" {
		t.Fatalf("decrypt: %q %v", plain, err)
	}
	other, _ := LoadCrypto(filepath.Join(t.TempDir(), "other.key"))
	if _, err := other.Decrypt(sealed); err == nil {
		t.Fatal("a different key opened the box")
	}
}

func TestSitesSaveKeepsSecrets(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCrypto(store.KeyFile())
	if err != nil {
		t.Fatal(err)
	}
	sites := NewSites(store.SitesFile(), c, func() Site { return Local("") })
	saved, err := sites.Save(SiteFromInput(map[string]any{
		"name": "web", "protocol": "sftp", "host": "example.org", "username": "me", "password": "pw",
	}))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(store.SitesFile())
	if strings.Contains(string(raw), `"pw"`) {
		t.Fatal("password stored in plain text")
	}
	// An edit without a password keeps the stored one.
	edited := saved
	edited.Password = ""
	edited.Name = "renamed"
	if _, err := sites.Save(edited); err != nil {
		t.Fatal(err)
	}
	found, err := sites.Find(saved.ID)
	if err != nil || found.Password != "pw" || found.Name != "renamed" {
		t.Fatalf("after edit: %+v %v", found, err)
	}

}

func TestHostKeys(t *testing.T) {
	h := NewHostKeys(filepath.Join(t.TempDir(), "known_hosts.json"))
	if s, _ := h.Verify("Host", 22, "SHA256:aaa"); s != "new" {
		t.Fatal(s)
	}
	if s, _ := h.Verify("host", 22, "SHA256:aaa"); s != "match" {
		t.Fatal(s)
	}
	if s, want := h.Verify("host", 22, "SHA256:bbb"); s != "changed" || want != "SHA256:aaa" {
		t.Fatal(s, want)
	}
	h.Forget("host", 22)
	if s, _ := h.Verify("host", 22, "SHA256:bbb"); s != "new" {
		t.Fatal(s)
	}
}
