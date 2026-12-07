// Xiaomi Home token login and encrypted RPC transport adapted from the MIT
// go2rtc v1.10.0 pkg/xiaomi/cloud.go. See LICENSE.go2rtc.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rc4"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	accountHost = "account.xiaomi.com"
	stsHost     = "sts.api.io.mi.com"
	loginURL    = "https://" + accountHost + "/pass/serviceLogin?_json=true&sid=xiaomiio"
)

var errCloud = errors.New("Xiaomi Home request rejected")

// appSession is compatible with the existing service profile. It never contains
// the account pass token.
type appSession struct {
	UserID   string `json:"user_id"`
	Cookies  string `json:"cookies"`
	Security []byte `json:"security"`
}

type cloudClient struct {
	loginClient *http.Client
	apiClient   *http.Client
	baseURL     string
	session     appSession
}

type originTransport struct {
	base  http.RoundTripper
	hosts []string
}

func (t originTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u := req.URL
	if u.Scheme == "https" && u.User == nil && u.Opaque == "" && u.Port() == "" {
		for _, host := range t.hosts {
			if strings.EqualFold(u.Host, host) {
				return t.base.RoundTrip(req)
			}
		}
	}
	return nil, errCloud
}

func newCloud(region string, transport http.RoundTripper) (*cloudClient, error) {
	apiHost := "api.io.mi.com"
	switch region {
	case "cn":
	case "sg", "de", "us", "ru", "i2":
		apiHost = region + "." + apiHost
	default:
		return nil, errCloud
	}
	if transport == nil {
		base := http.DefaultTransport.(*http.Transport).Clone()
		base.Proxy = nil
		transport = base
	}
	return &cloudClient{
		loginClient: &http.Client{
			Transport: originTransport{transport, []string{accountHost, stsHost, apiHost}},
			Timeout:   12 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 6 {
					return errCloud
				}
				if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					req.Header.Del("Cookie")
				}
				return nil
			},
		},
		apiClient: &http.Client{
			Transport:     originTransport{transport, []string{apiHost}},
			Timeout:       12 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return errCloud },
		},
		baseURL: "https://" + apiHost + "/app",
	}, nil
}

func (c *cloudClient) restoreAppSession(s appSession) error {
	if !accountIDPattern.MatchString(s.UserID) || len(s.Security) == 0 || len(s.Security) > 128 || len(s.Cookies) > 8192 {
		return errCloud
	}
	cookies, err := http.ParseCookie(s.Cookies)
	if err != nil || len(cookies) != 3 {
		return errCloud
	}
	values := make(map[string]string, len(cookies))
	for _, cookie := range cookies {
		if cookie.Valid() != nil {
			return errCloud
		}
		values[cookie.Name] = cookie.Value
	}
	if _, found := values["cUserId"]; !found || values["userId"] != s.UserID || values["serviceToken"] == "" {
		return errCloud
	}
	s.Cookies = sessionCookies(s.UserID, values["cUserId"], values["serviceToken"])
	c.session = s
	return nil
}

func sessionCookies(userID, cUserID, serviceToken string) string {
	return "userId=" + userID + "; cUserId=" + cUserID + "; serviceToken=" + serviceToken
}

func (c *cloudClient) login(ctx context.Context, userID, passToken string) (appSession, error) {
	cookie := &http.Cookie{Name: "passToken", Value: passToken}
	if !accountIDPattern.MatchString(userID) || !visibleASCII(passToken, 4096) || cookie.Valid() != nil {
		return appSession{}, errCloud
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loginURL, nil)
	if err != nil {
		return appSession{}, errCloud
	}
	req.AddCookie(&http.Cookie{Name: "userId", Value: userID})
	req.AddCookie(cookie)
	res, err := c.loginClient.Do(req)
	if err != nil {
		return appSession{}, errCloud
	}
	body, err := readResponse(res, 64<<10)
	data, ok := bytes.CutPrefix(body, []byte("&&&START&&&"))
	var reply struct {
		Security []byte `json:"ssecurity"`
		Location string `json:"location"`
	}
	if err != nil || !ok || json.Unmarshal(data, &reply) != nil || reply.Location == "" {
		return appSession{}, errCloud
	}
	return c.finishLogin(ctx, userID, reply.Location, reply.Security)
}

func (c *cloudClient) finishLogin(ctx context.Context, userID, location string, security []byte) (appSession, error) {
	values := make(map[string]string)
	for attempt := range 2 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		if err != nil {
			return appSession{}, errCloud
		}
		res, err := c.loginClient.Do(req)
		if err != nil {
			return appSession{}, errCloud
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return appSession{}, errCloud
		}
		final := res.Request.URL
		for current := res; current != nil; current = current.Request.Response {
			for _, cookie := range current.Cookies() {
				switch cookie.Name {
				case "userId", "cUserId", "serviceToken":
					if cookie.Valid() != nil || (cookie.Name == "userId" && cookie.Value != userID) {
						return appSession{}, errCloud
					}
					values[cookie.Name] = cookie.Value
				}
			}
			if pragma := current.Header.Get("Extension-Pragma"); pragma != "" {
				var extension struct {
					Security []byte `json:"ssecurity"`
				}
				if json.Unmarshal([]byte(pragma), &extension) != nil {
					return appSession{}, errCloud
				}
				security = extension.Security
			}
		}
		skip := final.Query().Get("skipUrl")
		if skip == "" || attempt == 1 {
			break
		}
		next, err := final.Parse(skip)
		if err != nil {
			return appSession{}, errCloud
		}
		location = next.String()
	}
	return appSession{UserID: userID, Cookies: sessionCookies(userID, values["cUserId"], values["serviceToken"]), Security: security}, nil
}

func (c *cloudClient) request(ctx context.Context, path string, input any, output any) error {
	data, err := json.Marshal(input)
	if err != nil {
		return errCloud
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:8]); err != nil {
		return errCloud
	}
	binary.BigEndian.PutUint32(nonce[8:], uint32(time.Now().Unix()/60))
	hasher := sha256.New()
	hasher.Write(c.session.Security)
	hasher.Write(nonce[:])
	key := hasher.Sum(nil)
	values := url.Values{"data": {string(data)}}
	values.Set("rc4_hash__", signature(path, values, key))
	for name, value := range values {
		ciphertext, err := crypt(key, []byte(value[0]))
		if err != nil {
			return errCloud
		}
		values.Set(name, base64.StdEncoding.EncodeToString(ciphertext))
	}
	values.Set("signature", signature(path, values, key))
	values.Set("_nonce", base64.StdEncoding.EncodeToString(nonce[:]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(values.Encode()))
	if err != nil {
		return errCloud
	}
	req.Header.Set("Cookie", c.session.Cookies)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := c.apiClient.Do(req)
	if err != nil {
		return errCloud
	}
	body, err := readResponse(res, 4<<20)
	if err != nil {
		return errCloud
	}
	ciphertext, err := base64.StdEncoding.DecodeString(string(body))
	if err != nil {
		return errCloud
	}
	plaintext, err := crypt(key, ciphertext)
	if err != nil {
		return errCloud
	}
	var envelope struct {
		Code   *int            `json:"code"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(plaintext, &envelope) != nil || envelope.Code == nil || *envelope.Code != 0 ||
		len(envelope.Result) == 0 || bytes.Equal(envelope.Result, []byte("null")) {
		return errCloud
	}
	if json.Unmarshal(envelope.Result, output) != nil {
		return errCloud
	}
	return nil
}

func readResponse(res *http.Response, limit int64) ([]byte, error) {
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, errCloud
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, errCloud
	}
	return body, nil
}

func crypt(key, data []byte) ([]byte, error) {
	cipher, err := rc4.NewCipher(key)
	if err != nil {
		return nil, err
	}
	var discard [1024]byte
	cipher.XORKeyStream(discard[:], discard[:])
	output := make([]byte, len(data))
	cipher.XORKeyStream(output, data)
	return output, nil
}

func signature(path string, values url.Values, key []byte) string {
	text := http.MethodPost + "&" + path + "&data=" + values.Get("data")
	if values.Has("rc4_hash__") {
		text += "&rc4_hash__=" + values.Get("rc4_hash__")
	}
	text += "&" + base64.StdEncoding.EncodeToString(key)
	sum := sha1.Sum([]byte(text))
	return base64.StdEncoding.EncodeToString(sum[:])
}
