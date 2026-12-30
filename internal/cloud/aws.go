package cloud

// Amazon EC2: Elastic IPs, through the Query API. An Elastic IP is bound to
// its region and translated on Amazon's network.

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/awssig"
)

type aws struct {
	keyID, secret, region, base string
	http                        *http.Client
}

func newAWS(c Config) *aws {
	base := c.URL
	if base == "" {
		base = "https://ec2." + c.Region + ".amazonaws.com"
	}
	return &aws{keyID: c.AccessKeyID, secret: c.SecretKey, region: c.Region, base: strings.TrimRight(base, "/") + "/", http: &http.Client{Timeout: 60 * time.Second}}
}

func (a *aws) do(ctx context.Context, action string, params url.Values, out any) error {
	form := url.Values{"Action": {action}, "Version": {"2016-11-15"}}
	for k, v := range params {
		form[k] = v
	}
	body := form.Encode()
	req, err := http.NewRequestWithContext(ctx, "POST", a.base, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	awssig.Sign(req, []byte(body), a.keyID, a.secret, a.region, "ec2", time.Now())
	resp, err := a.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("request to %s failed: %w", req.URL.Host, ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Code    string `xml:"Errors>Error>Code"`
			Message string `xml:"Errors>Error>Message"`
		}
		_ = xml.Unmarshal(raw, &e)
		return fmt.Errorf("AWS HTTP %d: %s %s", resp.StatusCode, e.Code, e.Message)
	}
	if out == nil {
		return nil
	}
	return xml.Unmarshal(raw, out)
}

func (a *aws) Servers(ctx context.Context) ([]CloudServer, error) {
	var out []CloudServer
	params := url.Values{"MaxResults": {"500"}}
	for {
		var got struct {
			Instances []struct {
				ID   string `xml:"instanceId"`
				IP   string `xml:"ipAddress"`
				Tags []struct {
					Key   string `xml:"key"`
					Value string `xml:"value"`
				} `xml:"tagSet>item"`
			} `xml:"reservationSet>item>instancesSet>item"`
			Next string `xml:"nextToken"`
		}
		if err := a.do(ctx, "DescribeInstances", params, &got); err != nil {
			return nil, err
		}
		for _, i := range got.Instances {
			s := CloudServer{ID: i.ID, Scope: a.region, IPs: addrs(i.IP)}
			for _, t := range i.Tags {
				if t.Key == "Name" {
					s.Name = t.Value
				}
			}
			out = append(out, s)
		}
		if got.Next == "" {
			return out, nil
		}
		params.Set("NextToken", got.Next)
	}
}

func (a *aws) Addresses(ctx context.Context) ([]MovableAddress, error) {
	var got struct {
		Items []struct {
			IP         string `xml:"publicIp"`
			Allocation string `xml:"allocationId"`
			Instance   string `xml:"instanceId"`
		} `xml:"addressesSet>item"`
	}
	if err := a.do(ctx, "DescribeAddresses", nil, &got); err != nil {
		return nil, err
	}
	var out []MovableAddress
	for _, i := range got.Items {
		if i.Allocation != "" {
			out = append(out, MovableAddress{ID: i.Allocation, IP: address(i.IP), ServerID: i.Instance, Scope: a.region})
		}
	}
	return out, nil
}

func (a *aws) Move(ctx context.Context, id, serverID string) error {
	return a.do(ctx, "AssociateAddress", url.Values{"AllocationId": {id}, "InstanceId": {serverID}, "AllowReassociation": {"true"}}, nil)
}
