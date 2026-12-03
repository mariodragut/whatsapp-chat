// Package domain holds the shared types used by every other package.
package domain

import "time"

type Role string

const (
	RoleSiteManager Role = "site_manager"
	RoleAccountant  Role = "accountant"
)

type Channel string

const (
	ChannelWhatsApp Channel = "whatsapp"
	ChannelSim      Channel = "sim"
)

type User struct {
	Phone, Name string
	Role        Role
	Site        string
	Channel     Channel
}

type InboundKind string

const (
	InText   InboundKind = "text"
	InButton InboundKind = "button"
)

type Inbound struct {
	ID, From       string
	Kind           InboundKind
	Text, ButtonID string
	At             time.Time
	Channel        Channel
}

type Button struct{ ID, Title string }

type OutKind string

const (
	OutText     OutKind = "text"
	OutButtons  OutKind = "buttons"
	OutTemplate OutKind = "template"
)

type Template struct {
	Name, Lang     string
	Params         []string
	ButtonPayloads []string
}

type Outbound struct {
	To       string
	Kind     OutKind
	Text     string
	Buttons  []Button
	Template *Template
}

type RequestState string

const (
	StateReserved RequestState = "reserved"
	StateAwaiting RequestState = "awaiting_approval"
	StateApproved RequestState = "approved"
	StateRejected RequestState = "rejected"
)

type Request struct {
	ID                    int64
	Requester, Item, Site string
	Qty, InStock, ToBuy   int
	State                 RequestState
	DecidedBy             string
	CreatedAt, UpdatedAt  time.Time
}
