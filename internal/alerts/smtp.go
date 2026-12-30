package alerts

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/mail"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/notify"
)

// SMTP is the platform's mail server (Phase 20a). Email channels use it
// unless they carry their own server.
type SMTP notify.SMTP

// SMTPView is the SMTP configuration as the API shows it (no password).
type SMTPView struct {
	Configured  bool   `json:"configured"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	Username    string `json:"username"`
	HasPassword bool   `json:"hasPassword"`
	From        string `json:"from"`
	FromName    string `json:"fromName"`
}

const (
	settingSMTP = "smtp.config"
	smtpAAD     = "smtp-config"
)

// Validate checks the settings and fills in defaults.
func (c *SMTP) Validate() error {
	c.Host = strings.TrimSpace(c.Host)
	c.From = strings.TrimSpace(c.From)
	c.FromName = strings.TrimSpace(c.FromName)
	if c.Host == "" || strings.ContainsAny(c.Host, " /:") {
		return invalid("host is required (a name or address, without a port)")
	}
	if c.Security == "" {
		c.Security = "starttls"
	}
	switch c.Security {
	case "starttls", "tls", "none":
	default:
		return invalid("security must be starttls, tls or none")
	}
	if c.Port == 0 {
		c.Port = map[string]int{"starttls": 587, "tls": 465, "none": 25}[c.Security]
	}
	if c.Port < 1 || c.Port > 65535 {
		return invalid("port must be 1–65535")
	}
	if a, err := mail.ParseAddress(c.From); err != nil || a.Address != c.From {
		return invalid("from must be an email address like alerts@example.com")
	}
	if strings.ContainsAny(c.FromName, "\r\n<>\"") || len(c.FromName) > 60 {
		return invalid("from name may not contain quotes, < or > (at most 60 characters)")
	}
	if c.Password != "" && c.Username == "" {
		return invalid("a password needs a username")
	}
	return nil
}

func (m *Manager) smtpConfig(ctx context.Context) (*SMTP, error) {
	v, ok, err := m.st.GetSetting(ctx, settingSMTP)
	if err != nil || !ok {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return nil, err
	}
	b, err := m.box.Open(raw, []byte(smtpAAD))
	if err != nil {
		return nil, err
	}
	var c SMTP
	return &c, json.Unmarshal(b, &c)
}

// SMTP returns the platform SMTP settings without the password.
func (m *Manager) SMTP(ctx context.Context) (SMTPView, error) {
	c, err := m.smtpConfig(ctx)
	if err != nil || c == nil {
		return SMTPView{Security: "starttls", Port: 587}, err
	}
	return SMTPView{Configured: true, Host: c.Host, Port: c.Port, Security: c.Security, Username: c.Username,
		HasPassword: c.Password != "", From: c.From, FromName: c.FromName}, nil
}

// SetSMTP saves the platform SMTP settings. An empty password keeps the
// stored one while the username is unchanged.
func (m *Manager) SetSMTP(ctx context.Context, in SMTP) (SMTPView, error) {
	if in.Password == "" && in.Username != "" {
		if cur, err := m.smtpConfig(ctx); err == nil && cur != nil && cur.Username == in.Username {
			in.Password = cur.Password
		}
	}
	if err := in.Validate(); err != nil {
		return SMTPView{}, err
	}
	b, _ := json.Marshal(in)
	if err := m.st.SetSetting(ctx, settingSMTP, base64.StdEncoding.EncodeToString(m.box.Seal(b, []byte(smtpAAD)))); err != nil {
		return SMTPView{}, err
	}
	return m.SMTP(ctx)
}

// DeleteSMTP turns email off (channels with their own server keep working).
func (m *Manager) DeleteSMTP(ctx context.Context) error {
	return m.st.DeleteSetting(ctx, settingSMTP)
}

// TestSMTP sends a test email to one address and returns the server's error.
func (m *Manager) TestSMTP(ctx context.Context, to string) error {
	if a, err := mail.ParseAddress(to); err != nil || a.Address != to {
		return invalid("give one email address to send the test to")
	}
	c, err := m.smtpConfig(ctx)
	if err != nil {
		return err
	}
	if c == nil {
		return ErrNoSMTP
	}
	name, _ := m.brand()
	n := Notification{Kind: "test", Rule: "Test email", Severity: "info", Instance: name,
		Message: "Email from " + name + " reaches this address. Alerts will arrive like this.", At: m.now().UTC(), URL: m.dashboardURL()}
	return m.mail(ctx, *c, []string{to}, n)
}

func (m *Manager) brand() (string, []byte) {
	if m.Brand == nil {
		return "SynCloud", nil
	}
	name, logo := m.Brand()
	if name == "" {
		name = "SynCloud"
	}
	return name, logo
}

// sendEmail delivers n to an email channel: through its own server when it
// has one (channels from before Phase 20), else the platform's.
func (m *Manager) sendEmail(ctx context.Context, cfg ChannelConfig, n Notification) error {
	if cfg.SMTPHost != "" {
		return m.mail(ctx, SMTP(notify.ChannelSMTP(cfg)), cfg.To, n)
	}
	c, err := m.smtpConfig(ctx)
	if err != nil {
		return err
	}
	if c == nil {
		return ErrNoSMTP
	}
	return m.mail(ctx, *c, cfg.To, n)
}

func (m *Manager) mail(ctx context.Context, c SMTP, to []string, n Notification) error {
	name, logo := m.brand()
	fromName := c.FromName
	if fromName == "" {
		fromName = name
	}
	msg, err := notify.BuildMail(notify.Mail{From: c.From, FromName: fromName, To: to, Subject: n.Title(), Text: n.Text(),
		HTML: notify.RenderHTML(name, logo != nil, n), Logo: logo, At: n.At})
	if err != nil {
		return err
	}
	return notify.Deliver(ctx, notify.SMTP(c), to, msg)
}
