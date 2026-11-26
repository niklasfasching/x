package acme

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"
)

type DNSClient interface {
	Create(domain, record string) error
	Delete(domain, record string) error
}

type Spaceship struct {
	Key, Secret string
	Zones       []string
}

func (s *Spaceship) Create(domain, record string) error {
	if err := s.Put("_acme-challenge."+domain, map[string]any{"type": "TXT", "value": record}); err != nil {
		return err
	}
	time.Sleep(30 * time.Second)
	return nil
}

func (s *Spaceship) Delete(domain, record string) error {
	return s.do("DELETE", "_acme-challenge."+domain, map[string]any{"type": "TXT", "value": record})
}

func (s *Spaceship) Put(fqdn string, record map[string]any) error {
	return s.do("PUT", fqdn, record)
}

func (s *Spaceship) do(method, fqdn string, record map[string]any) error {
	c, zone := &http.Client{Timeout: 30 * time.Second}, ""
	for _, z := range s.Zones {
		if (fqdn == z || strings.HasSuffix(fqdn, "."+z)) && len(z) > len(zone) {
			zone = z
		}
	}
	if zone == "" {
		return fmt.Errorf("domain %q not in zones %q", fqdn, s.Zones)
	}
	url := fmt.Sprintf("https://spaceship.dev/api/v1/dns/records/%s", zone)
	name := strings.TrimSuffix(strings.TrimSuffix(fqdn, zone), ".")
	r := map[string]any{"name": cmp.Or(name, "@"), "ttl": 60}
	maps.Copy(r, record)
	var body []byte
	if method == "PUT" {
		body, _ = json.Marshal(map[string]any{"force": true, "items": []any{r}})
	} else {
		body, _ = json.Marshal([]any{r})
	}
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", s.Key)
	req.Header.Set("X-API-Secret", s.Secret)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 204 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("spaceship %s: %s %s", method, resp.Status, string(b))
	}
	return nil
}
