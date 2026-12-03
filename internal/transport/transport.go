// Package transport defines how the bot exchanges messages with a chat channel.
package transport

import (
	"context"

	"github.com/mariodragut/whatsapp-chat/internal/domain"
)

// Sender delivers one outbound message to its recipient.
type Sender interface {
	Send(ctx context.Context, m domain.Outbound) error
}

// InboundHandler receives one inbound message from a channel.
type InboundHandler func(ctx context.Context, in domain.Inbound)
