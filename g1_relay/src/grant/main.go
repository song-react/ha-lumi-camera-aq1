package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"golang.org/x/crypto/salsa20/salsa"
)

const (
	model      = "lumi.camera.aq1"
	inputLimit = 32 << 10
	pageLimit  = 32
)

var (
	accountIDPattern = regexp.MustCompile(`^[0-9]{1,32}$`)
	deviceIDPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	mediaUIDPattern  = regexp.MustCompile(`^[A-Za-z0-9-]{12,32}$`)
)

type profile struct {
	Region   string     `json:"region"`
	DeviceID string     `json:"device_id"`
	Session  appSession `json:"app_session"`
}

type initialProfile struct {
	Region    string `json:"region"`
	DeviceID  string `json:"device_id"`
	UserID    string `json:"user_id"`
	PassToken string `json:"pass_token"`
}

type grant struct {
	UID       string `json:"uid"`
	PublicKey string `json:"public_key"`
	Sign      string `json:"sign"`
	MediaKey  string `json:"media_key"`
}

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "issue" && os.Args[1] != "init") {
		fmt.Fprintln(os.Stderr, "Usage: grant {init|issue} < private-input.json")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Stdin, os.Stdout, nil); err != nil {
		// All run errors are fixed messages. Never log a cloud response or URL.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(mode string, input io.Reader, output io.Writer, transport http.RoundTripper) error {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	var p profile
	var account initialProfile
	switch mode {
	case "init":
		if err := readInput(input, &account); err != nil {
			return err
		}
		p.Region, p.DeviceID = account.Region, account.DeviceID
	case "issue":
		if err := readInput(input, &p); err != nil {
			return err
		}
	default:
		return errors.New("invalid grant mode")
	}
	if !deviceIDPattern.MatchString(p.DeviceID) {
		return errors.New("invalid camera device ID")
	}
	cloud, err := newCloud(p.Region, transport)
	if err != nil {
		return errors.New("unsupported Xiaomi Home region")
	}
	if mode == "init" {
		p.Session, err = cloud.login(ctx, account.UserID, account.PassToken)
		if err != nil {
			return errors.New("Xiaomi account authorization failed")
		}
	}
	if err := cloud.restoreAppSession(p.Session); err != nil {
		return errors.New("invalid Xiaomi Home app session")
	}
	if err := verifyOwnerCamera(ctx, cloud, p.DeviceID); err != nil {
		return err
	}
	if mode == "init" {
		return writeOutput(output, p)
	}
	video, err := issueGrant(ctx, cloud, p.DeviceID)
	if err != nil {
		return err
	}
	return writeOutput(output, video)
}

func readInput(input io.Reader, target any) error {
	data, err := io.ReadAll(io.LimitReader(input, inputLimit+1))
	if err != nil || len(data) > inputLimit {
		return errors.New("cannot read private JSON input")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(target) != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("invalid private JSON input")
	}
	return nil
}

func writeOutput(output io.Writer, value any) error {
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return errors.New("cannot write private JSON output")
	}
	return nil
}

func verifyOwnerCamera(ctx context.Context, cloud *cloudClient, deviceID string) error {
	var result struct {
		More   bool   `json:"has_more"`
		Cursor string `json:"next_start_did"`
		List   []struct {
			DID   string          `json:"did"`
			Model string          `json:"model"`
			Owner json.RawMessage `json:"uid"`
		} `json:"list"`
	}
	input := struct {
		DIDs   []string `json:"dids"`
		Cursor string   `json:"start_did,omitempty"`
	}{DIDs: []string{deviceID}}
	seen := make(map[string]bool)
	for range pageLimit {
		result.List, result.More, result.Cursor = nil, false, ""
		if err := cloud.request(ctx, "/v2/home/device_list_page", input, &result); err != nil {
			return errors.New("Xiaomi camera ownership lookup failed")
		}
		for _, device := range result.List {
			if device.DID != deviceID {
				continue
			}
			var owner json.Number
			if device.Model != model || json.Unmarshal(device.Owner, &owner) != nil || string(owner) != cloud.session.UserID {
				return errors.New("selected camera does not match the authorized owner and supported G1 model")
			}
			return nil
		}
		if !result.More {
			return errors.New("selected camera was not found in the Xiaomi Home account")
		}
		if result.Cursor == "" || seen[result.Cursor] {
			return errors.New("Xiaomi camera ownership lookup did not finish")
		}
		seen[result.Cursor], input.Cursor = true, result.Cursor
	}
	return errors.New("Xiaomi camera ownership lookup did not finish")
}

func issueGrant(ctx context.Context, cloud *cloudClient, deviceID string) (grant, error) {
	curve := ecdh.X25519()
	private, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return grant{}, errors.New("cannot generate an ephemeral video key")
	}
	public := hex.EncodeToString(private.PublicKey().Bytes())
	input := struct {
		DID       string `json:"did"`
		PublicKey string `json:"toSignAppData"`
	}{deviceID, public}
	var result struct {
		UID       string `json:"p2p_id"`
		DeviceKey string `json:"p2p_dev_public_key"`
		Sign      string `json:"signForAppData"`
	}
	if err := cloud.request(ctx, "/device/devicepass", input, &result); err != nil {
		return grant{}, errors.New("Xiaomi video authorization failed")
	}
	// The downstream SDK runner reads at most 2048 bytes from the pipe.
	if !mediaUIDPattern.MatchString(result.UID) || !visibleASCII(result.Sign, 512) {
		return grant{}, errors.New("Xiaomi returned an invalid video grant")
	}
	deviceKey, err := hex.DecodeString(result.DeviceKey)
	if err != nil {
		return grant{}, errors.New("Xiaomi returned an invalid video key")
	}
	key, err := curve.NewPublicKey(deviceKey)
	if err != nil {
		return grant{}, errors.New("Xiaomi returned an invalid video key")
	}
	shared, err := private.ECDH(key)
	if err != nil {
		return grant{}, errors.New("Xiaomi returned an invalid video key")
	}
	// NaCl box precomputation uses HSalsa20 over the X25519 shared secret.
	var mediaKey [32]byte
	salsa.HSalsa20(&mediaKey, &[16]byte{}, (*[32]byte)(shared), &salsa.Sigma)
	return grant{UID: result.UID, PublicKey: public, Sign: result.Sign, MediaKey: hex.EncodeToString(mediaKey[:])}, nil
}

func visibleASCII(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for i := range len(value) {
		if value[i] < 33 || value[i] > 126 {
			return false
		}
	}
	return true
}
