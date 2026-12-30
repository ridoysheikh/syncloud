package cloud

// Contabo: VIPs through its API, after contabo/cntb. SynCloud has not been
// tried against a real Contabo account; which VIPs a server may take is not
// documented, so it moves them only within one data center.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type contabo struct {
	cfg        Config
	base, auth string
	http       *http.Client

	mu     sync.Mutex
	token  string
	expiry time.Time
}

func newContabo(c Config) *contabo {
	base, auth := c.URL, c.AuthURL
	if base == "" {
		base = "https://api.contabo.com"
	}
	if auth == "" {
		auth = "https://auth.contabo.com/auth/realms/contabo/protocol/openid-connect/token"
	}
	return &contabo{cfg: c, base: strings.TrimRight(base, "/"), auth: auth, http: &http.Client{Timeout: 60 * time.Second}}
}

// send reads a response, turning a refusal into an error without the URL.
func (p *contabo) send(req *http.Request, out any) error {
	resp, err := p.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("request to %s failed: %w", req.URL.Host, ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("Contabo HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (p *contabo) accessToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.token != "" && time.Now().Before(p.expiry) {
		return p.token, nil
	}
	form := url.Values{"grant_type": {"password"}, "client_id": {p.cfg.ClientID}, "client_secret": {p.cfg.ClientSecret},
		"username": {p.cfg.Username}, "password": {p.cfg.Password}}
	req, err := http.NewRequestWithContext(ctx, "POST", p.auth, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var out struct {
		Token   string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	if err := p.send(req, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("Contabo gave no access token")
	}
	p.token, p.expiry = out.Token, time.Now().Add(time.Duration(out.Expires-30)*time.Second)
	return p.token, nil
}

// requestID is the random UUID Contabo wants with every call.
func requestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (p *contabo) do(ctx context.Context, method, path string, out any) error {
	token, err := p.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-request-id", requestID())
	return p.send(req, out)
}

type contaboPage struct {
	Total int `json:"totalPages"`
}

type contaboIP struct {
	V4 struct {
		IP string `json:"ip"`
	} `json:"v4"`
}

func (p *contabo) Servers(ctx context.Context) ([]CloudServer, error) {
	var out []CloudServer
	for page := 1; ; page++ {
		var got struct {
			Data []struct {
				ID          int64     `json:"instanceId"`
				Name        string    `json:"name"`
				DisplayName string    `json:"displayName"`
				DataCenter  string    `json:"dataCenter"`
				IP          contaboIP `json:"ipConfig"`
			} `json:"data"`
			Page contaboPage `json:"_pagination"`
		}
		if err := p.do(ctx, "GET", "/v1/compute/instances?size=100&page="+strconv.Itoa(page), &got); err != nil {
			return nil, err
		}
		for _, i := range got.Data {
			s := CloudServer{ID: strconv.FormatInt(i.ID, 10), Name: i.DisplayName, Scope: i.DataCenter, IPs: addrs(i.IP.V4.IP)}
			if s.Name == "" {
				s.Name = i.Name
			}
			out = append(out, s)
		}
		if page >= got.Page.Total {
			return out, nil
		}
	}
}

func (p *contabo) Addresses(ctx context.Context) ([]MovableAddress, error) {
	var out []MovableAddress
	for page := 1; ; page++ {
		var got struct {
			Data []struct {
				contaboIP
				ResourceID string `json:"resourceId"`
				Name       string `json:"resourceDisplayName"`
				DataCenter string `json:"dataCenter"`
			} `json:"data"`
			Page contaboPage `json:"_pagination"`
		}
		if err := p.do(ctx, "GET", "/v1/vips?size=100&page="+strconv.Itoa(page), &got); err != nil {
			return nil, err
		}
		for _, v := range got.Data {
			if v.V4.IP == "" {
				continue
			}
			// The assign calls name a VIP by its address.
			out = append(out, MovableAddress{ID: v.V4.IP, IP: address(v.V4.IP), ServerID: v.ResourceID, Scope: v.DataCenter, Configure: true})
		}
		if page >= got.Page.Total {
			return out, nil
		}
	}
}

func (p *contabo) Move(ctx context.Context, id, serverID string) error {
	list, err := p.Addresses(ctx)
	if err != nil {
		return err
	}
	vip := "/v1/vips/" + url.PathEscape(id) + "/instances/"
	for _, a := range list {
		if a.ID != id || a.ServerID == "" || a.ServerID == serverID {
			continue
		}
		if err := p.do(ctx, "DELETE", vip+url.PathEscape(a.ServerID), nil); err != nil {
			return err
		}
	}
	return p.do(ctx, "POST", vip+url.PathEscape(serverID), nil)
}
