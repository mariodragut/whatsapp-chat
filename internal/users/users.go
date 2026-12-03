// Package users loads the directory of known WhatsApp users from YAML.
package users

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

// Directory holds users keyed by normalized phone.
type Directory struct {
	byPhone map[string]domain.User
	order   []domain.User
}

type fileUser struct {
	Phone   string `yaml:"phone"`
	Name    string `yaml:"name"`
	Role    string `yaml:"role"`
	Site    string `yaml:"site"`
	Channel string `yaml:"channel"`
}

type file struct {
	Users []fileUser `yaml:"users"`
}

// Normalize strips spaces, '+' and a leading "00" (Meta wa_id format).
func Normalize(phone string) string {
	r := strings.NewReplacer(" ", "", "+", "", "-", "", "(", "", ")", "")
	p := r.Replace(phone)
	return strings.TrimPrefix(p, "00")
}

// Load reads the users file. Users without a channel get defaultChannel.
func Load(path string, defaultChannel domain.Channel) (*Directory, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read users file: %w", err)
	}
	var f file
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse users file: %w", err)
	}
	d := &Directory{byPhone: map[string]domain.User{}}
	for i, fu := range f.Users {
		phone := Normalize(fu.Phone)
		if phone == "" {
			return nil, fmt.Errorf("user #%d: empty phone", i+1)
		}
		role := domain.Role(fu.Role)
		if role != domain.RoleSiteManager && role != domain.RoleAccountant {
			return nil, fmt.Errorf("user %s: unknown role %q", phone, fu.Role)
		}
		if role == domain.RoleSiteManager && fu.Site == "" {
			return nil, fmt.Errorf("user %s: site_manager requires site", phone)
		}
		ch := domain.Channel(fu.Channel)
		switch ch {
		case "":
			ch = defaultChannel
		case domain.ChannelWhatsApp, domain.ChannelSim:
		default:
			return nil, fmt.Errorf("user %s: unknown channel %q", phone, fu.Channel)
		}
		if _, dup := d.byPhone[phone]; dup {
			return nil, fmt.Errorf("duplicate phone %s", phone)
		}
		u := domain.User{Phone: phone, Name: fu.Name, Role: role, Site: fu.Site, Channel: ch}
		d.byPhone[phone] = u
		d.order = append(d.order, u)
	}
	return d, nil
}

// Get looks a user up by phone in any format.
func (d *Directory) Get(phone string) (domain.User, bool) {
	u, ok := d.byPhone[Normalize(phone)]
	return u, ok
}

// Accountants returns all accountants in file order.
func (d *Directory) Accountants() []domain.User {
	var out []domain.User
	for _, u := range d.order {
		if u.Role == domain.RoleAccountant {
			out = append(out, u)
		}
	}
	return out
}

// All returns every user in file order.
func (d *Directory) All() []domain.User {
	return append([]domain.User(nil), d.order...)
}
