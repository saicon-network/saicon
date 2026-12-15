package chain

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSignedReports(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	const consensus = "RbK0ReEqsjRKmzXAKtwApFYQRHnZsoAxq60Tn5m3pmk="
	id := strings.Repeat("a", 40)
	m := &NodeMonitor{network: "local"}
	handler, err := m.EnableReports(hex.EncodeToString(pub), id, consensus)
	require.NoError(t, err)
	catching := false
	now := time.Now()
	h := heartbeat{Network: "local", Sample: now.Unix(), Block: 70, BlockTime: now, Catching: &catching, Round: 71}
	post := func(node string, mutate bool) int {
		data, err := json.Marshal(h)
		require.NoError(t, err)
		sig := ed25519.Sign(key, bound(fingerprint(node), fingerprint(consensus), data))
		if mutate {
			data[3]++
		}
		r := httptest.NewRequest("POST", "/v1/node-observation", bytes.NewReader(data))
		r.Header.Set("X-Observation", hex.EncodeToString(sig))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	require.Equal(t, 403, post(id, true))
	require.Equal(t, 403, post("other", false))
	h.Sample -= 60
	require.Equal(t, 403, post(id, false))
	h.Sample += 60
	require.Equal(t, 204, post(id, false))
	require.Equal(t, 409, post(id, false))
	o := m.remote.observation(now)
	require.Equal(t, fingerprint(id), o.id)
	require.Equal(t, fingerprint(consensus), o.key)
	require.EqualValues(t, 70, o.block)
	require.EqualValues(t, 71, o.rounds[o.id])
	require.True(t, m.remote.observation(now.Add(20*time.Second)).partial)
}

func TestWaitForMatchingSample(t *testing.T) {
	now := time.Now()
	r := &receiver{id: "test", updated: make(chan struct{}, 1)}
	r.last.Store(&heartbeat{Sample: now.Unix() - 2, Block: 77})
	r.updated <- struct{}{} // pending notification from the wrong second
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan observation, 1)
	go func() { result <- r.waitForSample(ctx, now) }()
	select {
	case got := <-result:
		t.Fatalf("accepted old sample: %v", got.block)
	case <-time.After(20 * time.Millisecond):
	}
	r.last.Store(&heartbeat{Sample: now.Unix(), Block: 78})
	r.updated <- struct{}{}
	got := <-result
	require.EqualValues(t, 78, got.block)
	require.Equal(t, now, got.sampled)
	// Report arrived before local poll.
	require.EqualValues(t, 78, r.waitForSample(ctx, now).block)
	cancel()
	require.True(t, r.waitForSample(ctx, now.Add(time.Second)).partial)
}
