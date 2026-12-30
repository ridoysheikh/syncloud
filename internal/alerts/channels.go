package alerts

// The channels themselves are in internal/notify, which the watchdog shares.

import "github.com/ridoysheikh/syncloud/internal/notify"

type (
	// ChannelConfig holds every channel type's settings.
	ChannelConfig = notify.ChannelConfig
	// Notification is what a channel delivers.
	Notification = notify.Notification
)

var (
	// ChannelTypes lists the supported channels.
	ChannelTypes = notify.ChannelTypes
	// Send delivers a notification through one channel.
	Send = notify.Send
	// ErrNoSMTP means email can't be sent until SMTP is set up.
	ErrNoSMTP = notify.ErrNoSMTP
)
