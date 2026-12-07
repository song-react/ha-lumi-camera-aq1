package main

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/crypto/nacl/box"
)

var fixtureSession = appSession{
	UserID:   "401",
	Cookies:  "userId=401; cUserId=fixture; serviceToken=unit-test-only",
	Security: []byte("synthetic-security"),
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(r *http.Request, status int, body string) *http.Response {
	return &http.Response{Request: r, StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func requestKey(t *testing.T, r *http.Request) []byte {
	t.Helper()
	if r.Method != http.MethodPost || r.Header.Get("Cookie") != fixtureSession.Cookies || r.ParseForm() != nil {
		t.Fatal("unexpected authenticated RPC request")
	}
	nonce, err := base64.StdEncoding.DecodeString(r.Form.Get("_nonce"))
	if err != nil || len(nonce) != 12 {
		t.Fatal("invalid RPC nonce")
	}
	key := sha256.Sum256(append(bytes.Clone(fixtureSession.Security), nonce...))
	return key[:]
}

func rpcData(t *testing.T, r *http.Request, key []byte) map[string]json.RawMessage {
	t.Helper()
	body, err := base64.StdEncoding.DecodeString(r.Form.Get("data"))
	if err != nil {
		t.Fatal("invalid RPC body")
	}
	decoded, err := crypt(key, body)
	var result map[string]json.RawMessage
	if err != nil || json.Unmarshal(decoded, &result) != nil {
		t.Fatal("invalid decrypted RPC body")
	}
	return result
}

func encryptedResponse(t *testing.T, r *http.Request, key []byte, data string) *http.Response {
	t.Helper()
	body, err := crypt(key, []byte(data))
	if err != nil {
		t.Fatal("cannot encode RPC fixture")
	}
	return response(r, http.StatusOK, base64.StdEncoding.EncodeToString(body))
}

func profileInput(t *testing.T) *bytes.Reader {
	t.Helper()
	body, err := json.Marshal(profile{Region: "sg", DeviceID: "unit-camera", Session: fixtureSession})
	if err != nil {
		t.Fatal("cannot encode profile fixture")
	}
	return bytes.NewReader(body)
}

func TestIssueVerifiesOwnerPagesAndProducesNaClKey(t *testing.T) {
	device, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	var public [32]byte
	transport := fakeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "sg.api.io.mi.com" {
			t.Fatal("wrong region")
		}
		key := requestKey(t, r)
		data := rpcData(t, r, key)
		switch calls {
		case 1:
			if r.URL.Path != "/app/v2/home/device_list_page" || string(data["dids"]) != `["unit-camera"]` {
				t.Fatal("not an exact camera lookup")
			}
			return encryptedResponse(t, r, key, `{"code":0,"result":{"has_more":true,"next_start_did":"next","list":[]}}`), nil
		case 2:
			if string(data["start_did"]) != `"next"` {
				t.Fatal("pagination cursor was lost")
			}
			return encryptedResponse(t, r, key, `{"code":0,"result":{"list":[{"did":"unit-camera","uid":401,"model":"lumi.camera.aq1"}]}}`), nil
		case 3:
			if r.URL.Path != "/app/device/devicepass" || string(data["did"]) != `"unit-camera"` {
				t.Fatal("video grant target changed")
			}
			var requested string
			if json.Unmarshal(data["toSignAppData"], &requested) != nil {
				t.Fatal("invalid client public key")
			}
			decoded, err := hex.DecodeString(requested)
			if err != nil || len(decoded) != 32 {
				t.Fatal("invalid client public key")
			}
			copy(public[:], decoded)
			payload := `{"code":0,"result":{"p2p_id":"synthetic-p2p-id","p2p_dev_public_key":"` +
				hex.EncodeToString(device.PublicKey().Bytes()) + `","signForAppData":"synthetic-signature"}}`
			return encryptedResponse(t, r, key, payload), nil
		default:
			t.Fatal("unexpected extra RPC")
			return nil, nil
		}
	})
	var out bytes.Buffer
	if err := run("issue", profileInput(t), &out, transport); err != nil {
		t.Fatal(err)
	}
	var got grant
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var expected [32]byte
	box.Precompute(&expected, &public, (*[32]byte)(device.Bytes()))
	if got != (grant{"synthetic-p2p-id", hex.EncodeToString(public[:]), "synthetic-signature", hex.EncodeToString(expected[:])}) {
		t.Fatal("grant fields or precomputed media key changed")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(out.Bytes(), &fields) != nil || len(fields) != 4 {
		t.Fatal("grant output contains unexpected fields")
	}
}

func TestIssueRejectsWrongOwnerOrModelWithoutGrant(t *testing.T) {
	for _, record := range []string{
		`{"did":"unit-camera","uid":402,"model":"lumi.camera.aq1"}`,
		`{"did":"unit-camera","uid":"401","model":"lumi.camera.gwagl01"}`,
		`{"did":"unit-camera","model":"lumi.camera.aq1"}`,
	} {
		transport := fakeTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/app/v2/home/device_list_page" {
				t.Fatal("unauthorized grant request")
			}
			return encryptedResponse(t, r, requestKey(t, r), `{"code":0,"result":{"list":[`+record+`]}}`), nil
		})
		var out bytes.Buffer
		err := run("issue", profileInput(t), &out, transport)
		if err == nil || err.Error() != "selected camera does not match the authorized owner and supported G1 model" || out.Len() != 0 {
			t.Fatal("owner or model mismatch was not rejected cleanly")
		}
	}
}

func TestInitOutputsCompatiblePrivateProfile(t *testing.T) {
	transport := fakeTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case accountHost:
			if r.URL.String() != loginURL || !strings.Contains(r.Header.Get("Cookie"), "passToken=fixture-token") {
				t.Fatal("incorrect account authorization request")
			}
			return response(r, http.StatusOK, `&&&START&&&{"location":"https://sts.api.io.mi.com/sts","ssecurity":"`+
				base64.StdEncoding.EncodeToString(fixtureSession.Security)+`"}`), nil
		case stsHost:
			if r.Header.Get("Cookie") != "" {
				t.Fatal("account credentials crossed login origins")
			}
			res := response(r, http.StatusOK, "")
			res.Header.Add("Set-Cookie", "userId=401")
			res.Header.Add("Set-Cookie", "cUserId=fixture")
			res.Header.Add("Set-Cookie", "serviceToken=unit-test-only")
			return res, nil
		case "sg.api.io.mi.com":
			return encryptedResponse(t, r, requestKey(t, r), `{"code":0,"result":{"list":[{"did":"unit-camera","uid":"401","model":"lumi.camera.aq1"}]}}`), nil
		default:
			t.Fatal("unexpected origin")
			return nil, nil
		}
	})
	input := strings.NewReader(`{"region":"sg","device_id":"unit-camera","user_id":"401","pass_token":"fixture-token"}`)
	var out bytes.Buffer
	if err := run("init", input, &out, transport); err != nil {
		t.Fatal(err)
	}
	var got profile
	if err := readInput(bytes.NewReader(out.Bytes()), &got); err != nil || got.Region != "sg" || got.DeviceID != "unit-camera" ||
		got.Session.UserID != fixtureSession.UserID || got.Session.Cookies != fixtureSession.Cookies ||
		!bytes.Equal(got.Session.Security, fixtureSession.Security) || bytes.Contains(out.Bytes(), []byte("fixture-token")) {
		t.Fatal("incompatible service profile or pass token retained")
	}
}

func TestRejectsRedirectAndNonVendorLoginURL(t *testing.T) {
	for _, mode := range []string{"init", "issue"} {
		var calls int
		transport := fakeTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls != 1 {
				t.Fatal("followed a non-vendor destination")
			}
			if mode == "init" {
				return response(r, http.StatusOK, `&&&START&&&{"location":"https://untrusted.invalid/private"}`), nil
			}
			res := response(r, http.StatusTemporaryRedirect, "")
			res.Header.Set("Location", "https://sg.api.io.mi.com/unexpected")
			return res, nil
		})
		var in io.Reader = profileInput(t)
		if mode == "init" {
			in = strings.NewReader(`{"region":"sg","device_id":"unit-camera","user_id":"401","pass_token":"fixture-token"}`)
		}
		var out bytes.Buffer
		if err := run(mode, in, &out, transport); err == nil || out.Len() != 0 || calls != 1 || strings.Contains(err.Error(), "private") {
			t.Fatal("redirect was not rejected safely")
		}
	}
}

func TestRejectsInvalidInputBeforeNetwork(t *testing.T) {
	transport := fakeTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input reached the transport")
		return nil, nil
	})
	for _, input := range []string{
		`{"region":"other","device_id":"unit-camera"}`,
		`{"region":"sg","device_id":"unit-camera","unexpected":true}`,
		`{"region":"sg","device_id":"unit-camera"} {}`,
		`{"region":"sg","device_id":"unit-camera","app_session":{"user_id":"401","cookies":"userId=402; cUserId=fixture; serviceToken=test","security":"dGVzdA=="}}`,
		strings.Repeat(" ", inputLimit+1),
	} {
		var out bytes.Buffer
		if err := run("issue", strings.NewReader(input), &out, transport); err == nil || out.Len() != 0 {
			t.Fatal("invalid input not rejected")
		}
	}
}
