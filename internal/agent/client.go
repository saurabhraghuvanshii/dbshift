package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/saurabhraghuvanshii/dbshift/internal/destination"
)

// Files are the certificates one side uses. They are read for every
// connection, so they can be replaced without a restart.
type Files struct {
	CA, Cert, Key string
}

func (f Files) load() (*x509.CertPool, tls.Certificate, error) {
	pem, err := os.ReadFile(f.CA)
	if err != nil {
		return nil, tls.Certificate{}, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, tls.Certificate{}, errors.New("no certificate in " + f.CA)
	}
	pair, err := tls.LoadX509KeyPair(f.Cert, f.Key)
	return pool, pair, err
}

// Client talks to agents on behalf of the control plane.
type Client struct {
	Policy destination.Policy
	Files  Files
}

// Status asks an agent how it is doing.
func (c *Client) Status(ctx context.Context, address string) (Status, error) {
	return c.call(ctx, address, http.MethodGet, "/v1/status", nil)
}

// Copy starts replacing the target. Repeating it for the same run joins the
// work already in progress.
func (c *Client) Copy(ctx context.Context, address string, r CopyRequest) (Status, error) {
	return c.call(ctx, address, http.MethodPost, "/v1/copy", r)
}

// Discard starts putting the original server back. It can be repeated.
func (c *Client) Discard(ctx context.Context, address string, r DiscardRequest) (Status, error) {
	return c.call(ctx, address, http.MethodPost, "/v1/discard", r)
}

func (c *Client) call(ctx context.Context, address, method, path string, body any) (Status, error) {
	var status Status
	ca, pair, err := c.Files.load()
	if err != nil {
		return status, &Error{Message: "DBShift's certificate for talking to agents is missing or not valid.", Err: err}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return status, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+address+path, bytes.NewReader(raw))
	if err != nil {
		return status, &Error{Message: "The agent address is not valid.", Err: err}
	}
	transport := &http.Transport{
		DialContext:       c.Policy.DialContext,
		TLSClientConfig:   &tls.Config{RootCAs: ca, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13},
		DisableKeepAlives: true,
	}
	client := http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var badCert *tls.CertificateVerificationError
		switch {
		case errors.Is(err, destination.ErrBlocked):
			return status, &Error{Message: "The agent's address is not on the allowlist of destinations.", Refused: true, Err: err}
		case errors.As(err, &badCert):
			return status, &Error{Message: "The agent's certificate could not be verified.", Err: err}
		}
		return status, &Error{Message: "The agent on the target cannot be reached.", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		answer := &Error{Refused: resp.StatusCode == http.StatusConflict}
		if decoder.Decode(answer) != nil || answer.Message == "" {
			answer.Message = "The agent returned an error. Its log has the details."
		}
		return status, answer
	}
	if err := decoder.Decode(&status); err != nil {
		return status, &Error{Message: "The agent's answer could not be read.", Err: err}
	}
	return status, nil
}
