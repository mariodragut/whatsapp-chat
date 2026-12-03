package users

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

func writeYAML(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "users.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNormalize(t *testing.T) {
	for _, in := range []string{"+40 712 345 678", "0040712345678", "40712345678"} {
		if got := Normalize(in); got != "40712345678" {
			t.Errorf("Normalize(%q)=%q", in, got)
		}
	}
}

func TestLoadUsers(t *testing.T) {
	p := writeYAML(t, `users:
  - {phone: "+40 700 000 001", name: Ion, role: site_manager, site: Alpha, channel: sim}
  - {phone: "+40700000002", name: Maria, role: site_manager, site: Beta}
  - {phone: "+40700000003", name: Ana, role: accountant}
  - {phone: "0040700000004", name: Dan, role: accountant, channel: whatsapp}
`)
	d, err := Load(p, domain.ChannelWhatsApp)
	if err != nil {
		t.Fatal(err)
	}
	u, ok := d.Get("40700000001")
	if !ok || u.Name != "Ion" || u.Channel != domain.ChannelSim || u.Site != "Alpha" {
		t.Fatalf("got %+v %v", u, ok)
	}
	if _, ok := d.Get("+40 700 000 004"); !ok {
		t.Fatal("format-insensitive lookup failed")
	}
	if len(d.Accountants()) != 2 {
		t.Fatalf("accountants=%d", len(d.Accountants()))
	}
	if len(d.All()) != 4 {
		t.Fatalf("all=%d", len(d.All()))
	}
	m, _ := d.Get("40700000002")
	if m.Channel != domain.ChannelWhatsApp {
		t.Fatalf("default channel not applied: %q", m.Channel)
	}
}

func TestLoadUsersRejects(t *testing.T) {
	cases := map[string]string{
		"unknown role": `users: [{phone: "1", name: A, role: boss}]`,
		"duplicate":    `users: [{phone: "+40 1", name: A, role: accountant}, {phone: "401", name: B, role: accountant}]`,
		"no site":      `users: [{phone: "1", name: A, role: site_manager}]`,
	}
	for name, body := range cases {
		if _, err := Load(writeYAML(t, body), domain.ChannelSim); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
