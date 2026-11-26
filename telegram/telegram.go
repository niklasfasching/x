package telegram

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/niklasfasching/x/util"
)

type T struct {
	Token string
	Client
	offset int
}

type Client interface {
	Do(*http.Request) (*http.Response, error)
}

type Update struct {
	Message  `json:"message"`
	UpdateID int `json:"update_id"`
}

type Message struct {
	Text string `json:"text"`
	Date int64  `json:"date"`
	Chat `json:"chat"`
}

type Chat struct {
	Name string `json:"username"`
	ID   int    `json:"id"`
}

var apiURL = "https://api.telegram.org"

func New(token string) *T { return &T{Token: token, Client: http.DefaultClient} }

func (t *T) Start(ctx context.Context, onMsg func(Message)) error {
	if t.Client == nil {
		t.Client = http.DefaultClient
	}
	for {
		us, err := util.RetryContext(ctx, t.GetUpdates, 60, 5*time.Second)
		if err != nil {
			return err
		}
		for _, u := range us {
			onMsg(u.Message)
			t.offset = u.UpdateID + 1
		}
	}
}

func (t *T) GetUpdates(ctx context.Context) ([]Update, error) {
	u, err := url.Parse(t.url("getUpdates"))
	if err != nil {
		return nil, err
	}
	vs := url.Values{}
	vs.Add("timeout", "300") // 5 min
	if t.offset != 0 {
		vs.Add("offset", strconv.Itoa(t.offset))
	}
	u.RawQuery = vs.Encode()
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	res, err := t.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	bs, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	v := struct {
		Ok     bool
		Result []Update
	}{}
	if err := json.Unmarshal(bs, &v); err != nil {
		return nil, err
	} else if !v.Ok {
		return nil, fmt.Errorf("unexpected response: %s", string(bs))
	}
	return v.Result, nil
}

func (t *T) Send(chatID int, kind string, kvs ...string) (int, error) {
	switch kind {
	case "text":
		return t.SendMessage(chatID, kvs...)
	case "photo", "audio":
		return t.SendMultipart(chatID, "send"+strings.ToUpper(kind[:1])+kind[1:], kvs...)
	default:
		return 0, fmt.Errorf("unknown kind: %q", kind)
	}
}

func (t *T) SendMessage(chatID int, kvs ...string) (int, error) {
	vs := url.Values{"chat_id": {strconv.Itoa(chatID)}}
	if len(kvs)%2 != 0 {
		return 0, fmt.Errorf("number of kvs must be even: %v", kvs)
	}
	for i := 0; i < len(kvs); i += 2 {
		vs.Add(kvs[i], kvs[i+1])
	}
	r := struct{ Result struct{ Message_id int } }{}
	if err := t.POST("sendMessage", vs, &r); err != nil {
		return 0, err
	}
	return r.Result.Message_id, nil
}

func (t *T) SendMultipart(chatID int, method string, kvs ...string) (int, error) {
	if len(kvs)%2 != 0 {
		return 0, fmt.Errorf("number of kvs must be even: %v", kvs)
	}
	w := &bytes.Buffer{}
	mw := multipart.NewWriter(w)
	if err := mw.WriteField("chat_id", strconv.Itoa(chatID)); err != nil {
		return 0, err
	}
	f := strings.ToLower(strings.TrimPrefix(method, "send"))
	for i, name := 0, f; i < len(kvs); i += 2 {
		k, v := kvs[i], kvs[i+1]
		if k == "filename" {
			name = v
		} else if k == "data" {
			if data, err := base64.StdEncoding.DecodeString(v); err != nil {
				return 0, err
			} else if fw, err := mw.CreateFormFile(f, name); err != nil {
				return 0, err
			} else if _, err := fw.Write(data); err != nil {
				return 0, err
			}
		} else if err := mw.WriteField(k, v); err != nil {
			return 0, err
		}
	}
	if err := mw.Close(); err != nil {
		return 0, err
	}
	req, err := http.NewRequest("POST", t.url(method), w)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := t.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	bs, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err
	}
	r := struct {
		OK     bool
		Result struct{ Message_id int }
	}{}
	if err, c := json.Unmarshal(bs, &r), res.StatusCode; err != nil || !r.OK || c > 400 {
		return 0, fmt.Errorf("bad response (%v): %s (%q)", c, err, string(bs))
	}
	return r.Result.Message_id, nil
}

func (t *T) EditMessage(chatID, messageID int, kvs ...string) error {
	vs := url.Values{"chat_id": {strconv.Itoa(chatID)}, "message_id": {strconv.Itoa(messageID)}}
	if len(kvs)%2 != 0 {
		return fmt.Errorf("number of kvs must be even: %v", kvs)
	}
	for i := 0; i < len(kvs); i += 2 {
		vs.Add(kvs[i], kvs[i+1])
	}
	return t.POST("editMessageText", vs, nil)
}

func (t *T) POST(method string, vs url.Values, v any) error {
	req, err := http.NewRequest("POST", t.url(method), strings.NewReader(vs.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	res, err := t.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	bs, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	x := struct{ OK bool }{}
	if err, c := json.Unmarshal(bs, &x), res.StatusCode; err != nil || !x.OK || c > 400 {
		return fmt.Errorf("bad response (%v): %s (%q)", c, err, string(bs))
	} else if v == nil {
		return nil
	}
	return json.Unmarshal(bs, v)
}

func (t *T) url(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", cmp.Or(os.Getenv("TELEGRAM_API_URL"), apiURL), t.Token, method)
}
