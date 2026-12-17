package deviceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

const warmReadyHeader = "X-SpareMill-Warm-Ready"

type Scheduler interface {
	DeviceReported() error
	Claim(context.Context, string, int, int, string) (*protocol.Lease, error)
	Renew(context.Context, string, string) error
	Finish(context.Context, string, string) error
}

// Handler exposes device routes only. The settings UI has its own listener.
func Handler(reg *Registry, scheduler Scheduler, invalidLease error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if r.URL.Path == "/v1/pair" {
			if nonce := r.Header.Get(checkHeader); nonce != "" {
				reg.answerCheck(w, nonce)
				return
			}
			var req protocol.PairRequest
			if dec.Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			token, err := reg.pair(req)
			if err != nil {
				w.WriteHeader(403)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.Credential{Token: token})
			return
		}
		device := reg.AuthenticatedDevice(r)
		if device == "" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/heartbeat":
			var h protocol.Heartbeat
			if dec.Decode(&h) != nil || !validHeartbeat(h) {
				w.WriteHeader(400)
				return
			}
			reg.observe(device, h)
			if err := scheduler.DeviceReported(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(204)
			return
		case "/v1/progress":
			var p protocol.Progress
			if dec.Decode(&p) != nil || p.LeaseID == "" || (p.Stage != protocol.Accepted && p.Stage != protocol.VMCreated && p.Stage != protocol.RunnerStarting && p.Stage != protocol.RunnerInterrupted && p.Stage != protocol.VMDeleted) {
				w.WriteHeader(400)
				return
			}
			if err := reg.progress(device, p); err != nil {
				if errors.Is(err, errUnknownLease) {
					w.WriteHeader(409)
				} else {
					w.WriteHeader(503)
				}
				return
			}
			w.WriteHeader(204)
			return
		case "/v1/claim":
			var offer protocol.Offer
			if dec.Decode(&offer) != nil || !validOffer(offer) {
				w.WriteHeader(400)
				return
			}
			offer.WarmReady = r.Header.Get(warmReadyHeader) == "1"
			if !reg.observeOffer(device, offer, false) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if err := scheduler.DeviceReported(); err != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var lease *protocol.Lease
			var err error
			if multi, ok := scheduler.(interface {
				ClaimOffer(context.Context, string, protocol.Offer) (*protocol.Lease, error)
			}); ok {
				lease, err = multi.ClaimOffer(r.Context(), device, offer)
			} else {
				lease, err = scheduler.Claim(r.Context(), device, offer.CPUs, offer.MemoryMiB, offer.Arch)
			}
			if err != nil {
				w.WriteHeader(503)
				return
			}
			if lease == nil {
				w.WriteHeader(204)
				return
			}
			if err := reg.registerClaim(device, lease, offer.Arch); err != nil {
				// No device has received this JIT. Release it and allow reconciliation
				// to also retire it if the request context has been cancelled.
				_ = scheduler.Finish(r.Context(), device, lease.ID)
				w.WriteHeader(503)
				return
			}
			reg.observeOffer(device, offer, true)
			_ = json.NewEncoder(w).Encode(lease)
			return
		}
		var op func(context.Context, string, string) error
		switch r.URL.Path {
		case "/v1/renew":
			op = scheduler.Renew
		case "/v1/finish":
			op = scheduler.Finish
		default:
			w.WriteHeader(404)
			return
		}
		var req struct {
			ID string `json:"id"`
		}
		if dec.Decode(&req) != nil || req.ID == "" {
			w.WriteHeader(400)
			return
		}
		if err := op(r.Context(), device, req.ID); err != nil {
			if errors.Is(err, invalidLease) {
				w.WriteHeader(409)
			} else {
				w.WriteHeader(503)
			}
			return
		}
		if r.URL.Path == "/v1/renew" {
			reg.renewed(device, req.ID)
		}
		w.WriteHeader(204)
	})
}

func (reg *Registry) AuthenticatedDevice(r *http.Request) string {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		return ""
	}
	return reg.device(tok)
}

type responseError struct {
	path string
	code int
}

func (e responseError) StatusCode() int { return e.code }
func (e responseError) Error() string {
	return fmt.Sprintf("coordinator %s · HTTP %d", e.path, e.code)
}

type Client struct {
	base       string
	token      string
	httpClient *http.Client
}

func NewClient(address, token string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("请输入完整的 coordinator HTTPS 地址")
	}
	loopback := net.ParseIP(u.Hostname()).IsLoopback() || u.Hostname() == "localhost"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return nil, errors.New("远程连接需要 HTTPS")
	}
	return &Client{base: u.Scheme + "://" + u.Host, token: token, httpClient: &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) post(ctx context.Context, path string, payload, out any) (bool, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if offer, ok := payload.(protocol.Offer); ok && offer.WarmReady && path == "/v1/claim" {
		req.Header.Set(warmReadyHeader, "1")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == 204 {
		return false, nil
	}
	if res.StatusCode != 200 {
		return false, responseError{path: path, code: res.StatusCode}
	}
	if out != nil {
		err = json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(out)
	}
	return true, err
}
func (c *Client) Pair(ctx context.Context, name, code string) (string, error) {
	var cred protocol.Credential
	_, err := c.post(ctx, "/v1/pair", protocol.PairRequest{Name: name, Code: code}, &cred)
	if err == nil && cred.Token == "" {
		err = errors.New("coordinator 未返回设备凭据")
	}
	return cred.Token, err
}
func (c *Client) Claim(ctx context.Context, cpus, memoryMiB int, arch string) (*protocol.Lease, error) {
	var l protocol.Lease
	ok, err := c.post(ctx, "/v1/claim", protocol.Offer{CPUs: cpus, MemoryMiB: memoryMiB, Arch: arch}, &l)
	if !ok || err != nil {
		return nil, err
	}
	return &l, nil
}

// Only fall back on an explicit schema rejection from an older Coordinator.
// Never retry a timed out claim: the server may have issued a registration.
func (c *Client) ClaimWithSlots(ctx context.Context, cpus, memoryMiB int, arch string, slots int) (*protocol.Lease, error) {
	return c.ClaimOffer(ctx, protocol.Offer{CPUs: cpus, MemoryMiB: memoryMiB, Arch: arch, MaxRunners: max(slots, 1), Docker: true})
}

func (c *Client) ClaimOffer(ctx context.Context, offer protocol.Offer) (*protocol.Lease, error) {
	var l protocol.Lease
	ok, err := c.post(ctx, "/v1/claim", offer, &l)
	var rejected responseError
	if errors.As(err, &rejected) && rejected.code == http.StatusBadRequest {
		return c.Claim(ctx, offer.CPUs, offer.MemoryMiB, offer.Arch)
	}
	if !ok || err != nil {
		return nil, err
	}
	return &l, nil
}

func (c *Client) Renew(ctx context.Context, id string) error {
	_, err := c.post(ctx, "/v1/renew", map[string]string{"id": id}, nil)
	return err
}
func (c *Client) Finish(ctx context.Context, id string) error {
	_, err := c.post(ctx, "/v1/finish", map[string]string{"id": id}, nil)
	return err
}

func (c *Client) Heartbeat(ctx context.Context, h protocol.Heartbeat) error {
	_, err := c.post(ctx, "/v1/heartbeat", h, nil)
	// Older Coordinators reject new states. They can still show that this
	// device is online and will not accept work.
	var rejected responseError
	// v0.21 and earlier reject new JSON fields. Strip only the new details
	// first, retaining the real (possibly reduced) offer and slot limit.
	if (h.Sharing != nil || h.State == protocol.WaitingForLoad) && errors.As(err, &rejected) && rejected.code == http.StatusBadRequest {
		h.Sharing = nil
		if h.State == protocol.WaitingForLoad {
			h.State, h.CPUs, h.MemoryMiB, h.CapacityKnown = "paused", 0, 0, false
		}
		_, err = c.post(ctx, "/v1/heartbeat", h, nil)
	}
	if (h.Docker || h.MaxRunners != 0) && errors.As(err, &rejected) && rejected.code == http.StatusBadRequest {
		h.Docker, h.MaxRunners = false, 0
		_, err = c.post(ctx, "/v1/heartbeat", h, nil)
	}
	if protocol.AdmissionBlocked(h.State) && errors.As(err, &rejected) && rejected.code == http.StatusBadRequest {
		h.State = "paused"
		_, err = c.post(ctx, "/v1/heartbeat", h, nil)
	}
	return err
}
func (c *Client) ReportProgress(ctx context.Context, id, stage string) error {
	_, err := c.post(ctx, "/v1/progress", protocol.Progress{LeaseID: id, Stage: stage}, nil)
	return err
}
