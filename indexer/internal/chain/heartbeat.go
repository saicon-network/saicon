package chain

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

// An isolated full node can report outwards without exposing an RPC listener.
// The verification key is independent of every chain and SSH credential.
type heartbeat struct {
	Network   string
	Sample    int64
	Block     int64
	BlockTime time.Time
	Catching  *bool
	Round     int64
}

func fingerprint(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

// The pinned identities are included in the signed message, never on the wire.
func bound(id, key string, b []byte) []byte {
	return append([]byte("SAICON-nodes-v1:"+id+":"+key+":"), b...)
}

type receiver struct {
	public  ed25519.PublicKey
	id, key string
	last    atomic.Pointer[heartbeat]
	updated chan struct{}
}

func (m *NodeMonitor) EnableReports(public, id, key string) (http.Handler, error) {
	pub, err := hex.DecodeString(public)
	if err != nil || len(pub) != ed25519.PublicKeySize || !validID.MatchString(id) || len(key) != 44 {
		return nil, errors.New("invalid monitor binding")
	}
	r := &receiver{public: pub, id: fingerprint(id), key: fingerprint(key), updated: make(chan struct{}, 1)}
	m.remote = r
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sig, err := hex.DecodeString(req.Header.Get("X-Observation"))
		if req.Method != "POST" || err != nil || len(sig) != ed25519.SignatureSize {
			w.WriteHeader(404)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1024))
		var h heartbeat
		if err != nil || !ed25519.Verify(pub, bound(r.id, r.key, b), sig) || json.Unmarshal(b, &h) != nil || h.Network != m.network || h.Catching == nil || h.Block <= 0 || h.BlockTime.IsZero() || h.Round < 0 || h.Sample < time.Now().Unix()-15 || h.Sample > time.Now().Unix()+3 {
			w.WriteHeader(403)
			return
		}
		prior := r.last.Load()
		if (prior != nil && prior.Sample >= h.Sample) || !r.last.CompareAndSwap(prior, &h) {
			w.WriteHeader(409)
			return
		}
		// Coalesce notifications. The atomic value always holds the newest report.
		select {
		case r.updated <- struct{}{}:
		default:
		}
		w.WriteHeader(204)
	}), nil
}

func (r *receiver) observation(now time.Time) observation {
	h := r.last.Load()
	if h == nil || h.Sample != now.Unix() {
		return observation{partial: true}
	}
	return observation{id: r.id, key: r.key, block: h.Block, blockTime: h.BlockTime, catching: h.Catching, rounds: map[string]int64{r.id: h.Round}, sampled: now}
}

// Wait for delivery after starting the local RPC read. Never compare a
// previous cycle's height with the current one, even if the report is recent.
func (r *receiver) waitForSample(ctx context.Context, now time.Time) observation {
	for {
		if o := r.observation(now); !o.partial {
			return o
		}
		select {
		case <-r.updated:
		case <-ctx.Done():
			return observation{partial: true}
		}
	}
}

// Both hosts use the same wall-clock boundaries regardless of HTTP latency.
func untilCycle() time.Duration {
	const period = 20 * time.Second
	now := time.Now()
	return now.Truncate(period).Add(period).Sub(now)
}

func Report(ctx context.Context, network, base, dest string, seed []byte) error {
	u, err := url.Parse(dest)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(seed) != ed25519.SeedSize {
		return errors.New("invalid reporter configuration")
	}
	key := ed25519.NewKeyFromSeed(seed)
	for {
		if err := sendReport(ctx, network, base, dest, key); err != nil {
			fmt.Println("observation unavailable, retrying next cycle")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(untilCycle()):
		}
	}
}
func sendReport(ctx context.Context, network, base, dest string, key ed25519.PrivateKey) error {
	now := time.Now()
	o := observeStatus(ctx, base, network)
	if o.id == "" || o.key == "" || o.block == 0 || o.catching == nil {
		return errors.New("no local status")
	}
	h := heartbeat{Network: network, Sample: now.Unix(), Block: o.block, BlockTime: o.blockTime, Catching: o.catching}
	var state struct {
		Round struct {
			Step string `json:"height/round/step"`
		} `json:"round_state"`
	}
	if observeRPC(ctx, base+"/consensus_state", &state) {
		_, _ = fmt.Sscanf(state.Round.Step, "%d/", &h.Round)
	}
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", dest, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Observation", hex.EncodeToString(ed25519.Sign(key, bound(o.id, o.key, b))))
	resp, err := observerClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 204 {
		return errors.New("observation rejected")
	}
	return nil
}
