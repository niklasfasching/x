package oidc

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	Issuer, ClientID, ClientSecret, CallbackURL string
}

type Claims struct {
	Iss, Aud, Sub     string
	Exp               int64
	PreferredUsername string `json:"preferred_username"`
}

func (o *Client) AuthURL(state string) string {
	return o.Issuer + "/auth?" + url.Values{
		"response_type": {"code"},
		"client_id":     {o.ClientID},
		"redirect_uri":  {o.CallbackURL},
		"scope":         {"openid profile"},
		"state":         {state},
	}.Encode()
}

func (o *Client) Exchange(code string) (*Claims, error) {
	r, err := http.PostForm(o.Issuer+"/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {o.CallbackURL},
		"client_id":     {o.ClientID},
		"client_secret": {o.ClientSecret},
	})
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	t := struct {
		IDToken string `json:"id_token"`
	}{}
	if r.StatusCode != 200 {
		bs, _ := io.ReadAll(r.Body)
		return nil, fmt.Errorf("token endpoint: %d: %s", r.StatusCode, bs)
	} else if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
		return nil, err
	}
	jwt := strings.Split(t.IDToken, ".")
	if len(jwt) != 3 {
		return nil, fmt.Errorf("malformed id_token")
	}
	bs, err := base64.RawURLEncoding.DecodeString(jwt[1])
	if err != nil {
		return nil, err
	}
	// signature unchecked: the id_token comes via TLS directly from the token
	// endpoint, so TLS server validation stands in for it - see OIDC Core
	// §3.1.3.7 rule 6, https://openid.net/specs/openid-connect-core-1_0.html#IDTokenValidation
	c := &Claims{}
	if err := json.Unmarshal(bs, c); err != nil {
		return nil, err
	} else if c.Iss != o.Issuer || c.Aud != o.ClientID || time.Now().Unix() > c.Exp {
		return nil, fmt.Errorf("invalid id_token claims: %s", bs)
	}
	return c, nil
}
