package oidc

// Flow state that must survive the IdP redirect: the PKCE verifier, the CSRF
// state and the nonce, plus where to send the user back. It travels in a
// short-lived cookie signed with HMAC-SHA256 under a key derived from the
// client secret, so no server-side state is needed.
//
// Multi-replica caveat: the signing key is derived from OIDC_CLIENT_SECRET,
// so any replica sharing the secret can read and verify the cookie. There is
// no shared cache and no session affinity requirement; a cookie issued by one
// replica is verifiable by another as long as the browser round-trips it.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// FlowCookieName carries the signed flow state across the redirect.
const FlowCookieName = "cb_oidc_flow"

// flowTTL bounds how long a half-finished login may be resumed.
const flowTTL = 10 * time.Minute

// flowState is the payload inside the signed flow cookie.
type flowState struct {
	Verifier string `json:"v"` // PKCE verifier (code exchange secret)
	State    string `json:"s"` // CSRF state, echoed by the IdP
	Nonce    string `json:"n"` // binds the ID token to this flow
	ReturnTo string `json:"r,omitempty"`
	IssuedAt int64  `json:"t"`
}

// errFlowState is returned for missing, tampered or stale flow cookies.
var errFlowState = errors.New("oidc: flow state missing or invalid")

// randomURLString returns n bytes of entropy, URL-safe, unpadded.
func randomURLString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// newFlowState builds a fresh PKCE verifier, state and nonce.
func newFlowState(returnTo string) (*flowState, error) {
	verifier, err := randomURLString(32) // 43-char URL-safe string
	if err != nil {
		return nil, err
	}
	state, err := randomURLString(24)
	if err != nil {
		return nil, err
	}
	nonce, err := randomURLString(24)
	if err != nil {
		return nil, err
	}
	return &flowState{
		Verifier: verifier,
		State:    state,
		Nonce:    nonce,
		ReturnTo: returnTo,
		IssuedAt: time.Now().Unix(),
	}, nil
}

// s256Challenge returns the BASE64URL(SHA256(verifier)) PKCE challenge.
func s256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func flowKey(secret string) []byte {
	// Key derivation: HMAC(client secret, purpose) so the cookie key is
	// stable across replicas and restarts without a new config knob.
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte("company-brain/oidc/flow/v1"))
	return h.Sum(nil)
}

// encodeFlowState serialises and signs the flow state for the cookie.
func encodeFlowState(secret string, fs *flowState) (string, error) {
	body, err := json.Marshal(fs)
	if err != nil {
		return "", err
	}
	MAC := hmac.New(sha256.New, flowKey(secret))
	MAC.Write(body)
	sig := MAC.Sum(nil)
	return base64.RawURLEncoding.EncodeToString(body) + "." +
		base64.RawURLEncoding.EncodeToString(sig), nil
}

// decodeFlowState verifies the signature and TTL, then parses the payload.
func decodeFlowState(secret, encoded string) (*flowState, error) {
	body64, sig64, ok := strings.Cut(encoded, ".")
	if !ok {
		return nil, errFlowState
	}
	body, err := base64.RawURLEncoding.DecodeString(body64)
	if err != nil {
		return nil, errFlowState
	}
	sig, err := base64.RawURLEncoding.DecodeString(sig64)
	if err != nil {
		return nil, errFlowState
	}
	mac := hmac.New(sha256.New, flowKey(secret))
	mac.Write(body)
	if subtle.ConstantTimeCompare(mac.Sum(nil), sig) != 1 {
		return nil, errFlowState
	}
	var fs flowState
	if err := json.Unmarshal(body, &fs); err != nil {
		return nil, errFlowState
	}
	if time.Now().Unix()-fs.IssuedAt > int64(flowTTL.Seconds()) {
		return nil, errFlowState
	}
	return &fs, nil
}
