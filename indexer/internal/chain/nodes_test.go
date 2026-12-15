package chain

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNodeMonitor(t *testing.T) {
	const (
		key      = "RbK0ReEqsjRKmzXAKtwApFYQRHnZsoAxq60Tn5m3pmk="
		address  = "BF3F818695ADA407C1BA003CDB15F482CCB8BABB"
		operator = "saiconvaloper128d6d2qq4g5ej57vhuzseudffp4pxy4ln7red8"
	)
	id, peer, other := strings.Repeat("a", 40), strings.ToLower(address), strings.Repeat("b", 40)
	set, err := os.ReadFile("testdata/rpc-validators.json")
	require.NoError(t, err)
	staking, err := os.ReadFile("testdata/rest-staking-validators.json")
	require.NoError(t, err)
	registry, err := os.ReadFile("testdata/rest-registry-validators.json")
	require.NoError(t, err)
	var lost, missing, offline, duplicate, bonding atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		switch r.URL.Path {
		case "/a/status", "/b/status":
			node, h := id, 50
			validator := fmt.Sprintf(`,"validator_info":{"address":"%s","pub_key":{"type":"tendermint/PubKeyEd25519","value":"%s"}}`, address, key)
			if r.URL.Path == "/b/status" {
				node, h = other, 47
				if !duplicate.Load() {
					validator = ""
				}
			}
			_, _ = fmt.Fprintf(w, `{"result":{"node_info":{"id":"%s","network":"dev","moniker":"private"},"sync_info":{"latest_block_height":"%d","latest_block_time":"%s","catching_up":false}%s}}`, node, h, time.Now().UTC().Format(time.RFC3339), validator)
		case "/a/net_info", "/b/net_info":
			if lost.Load() {
				w.WriteHeader(503)
				return
			}
			_, _ = fmt.Fprintf(w, `{"result":{"peers":[{"node_info":{"id":"%s","network":"dev","listen_addr":"http://private","moniker":"validator"}},{"node_info":{"id":"%s","network":"dev"}}]}}`, peer, other)
		case "/a/dump_consensus_state", "/b/dump_consensus_state":
			_, _ = fmt.Fprintf(w, `{"result":{"round_state":{"height":"51"},"peers":[{"node_address":"%s@private","peer_state":{"round_state":{"height":"999"}}}]}}`, peer)
		case "/validators":
			if r.URL.Query().Get("height") != "50" {
				t.Error("wrong validator set height")
			}
			_, _ = w.Write(set)
		case "/saicon/chain/validatorregistry/v1/validators":
			if r.Header.Get("x-cosmos-block-height") != "50" {
				t.Error("wrong registry height")
			}
			w.Header().Set("X-Cosmos-Block-Height", "50")
			if bonding.Load() {
				_, _ = fmt.Fprint(w, strings.ReplaceAll(string(registry), "STATUS_ACTIVE", "STATUS_BONDING"))
			} else {
				_, _ = w.Write(registry)
			}
		case "/cosmos/staking/v1beta1/validators":
			if missing.Load() {
				w.WriteHeader(503)
				return
			}
			if r.Header.Get("x-cosmos-block-height") != "50" {
				t.Error("wrong staking height")
			}
			w.Header().Set("X-Cosmos-Block-Height", "50")
			_, _ = w.Write(staking)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	m, err := NewNodeMonitor("dev", server.URL+"/a,"+server.URL+"/b,"+server.URL+"/a/", server.URL, server.URL)
	require.NoError(t, err)
	require.Len(t, m.sources, 2)
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("GET", "/v1/nodes?source=http://private", nil))
		return w
	}
	require.Equal(t, 503, get().Code)
	now := time.Now()
	m.poll(context.Background(), now)
	s := m.latest.Load()
	require.False(t, s.Partial)
	require.False(t, s.Old)
	require.EqualValues(t, 50, s.Tip)
	require.Len(t, s.Nodes, 3)
	for _, n := range s.Nodes {
		switch n.ID {
		case m.alias(fingerprint(id)):
			require.Equal(t, operator, n.Operator)
			require.Equal(t, "active", n.Registry)
			require.True(t, *n.Active)
		case m.alias(fingerprint(peer)):
			require.Nil(t, n.Active)
			require.Zero(t, n.Block)
			require.EqualValues(t, 999, n.Round)
		case m.alias(fingerprint(other)):
			require.Nil(t, n.Active)
			require.EqualValues(t, 47, n.Block)
		default:
			t.Fatal("unexpected row")
		}
	}
	before := calls.Load()
	w := get()
	require.Equal(t, 200, w.Code)
	require.Equal(t, before, calls.Load())
	for _, private := range []string{id, peer, other, address, key, "private", "node_info", "peer_state", "moniker", server.URL} {
		require.NotContains(t, w.Body.String(), private)
	}
	bonding.Store(true)
	m.poll(context.Background(), now)
	for _, n := range m.latest.Load().Nodes {
		if n.ID == m.alias(fingerprint(id)) {
			require.True(t, *n.Active)
			require.Equal(t, "bonding", n.Registry)
		}
	}
	duplicate.Store(true)
	m.poll(context.Background(), now)
	for _, n := range m.latest.Load().Nodes {
		require.Nil(t, n.Active)
		require.Empty(t, n.Operator)
	}
	duplicate.Store(false)
	missing.Store(true)
	lost.Store(true)
	m.poll(context.Background(), now.Add(time.Second))
	s = m.latest.Load()
	require.True(t, s.Partial)
	require.Len(t, s.Nodes, 3)
	require.False(t, s.Nodes[2].Connected)
	for _, n := range s.Nodes {
		require.Empty(t, n.Operator)
	}
	offline.Store(true)
	m.poll(context.Background(), now.Add(6*time.Minute))
	require.Empty(t, m.latest.Load().Nodes)
	m.poll(context.Background(), now.Add(-time.Minute))
	require.Equal(t, 503, get().Code)
}

func TestNodeObserverTrustBoundary(t *testing.T) {
	for _, bad := range []string{"", "file:///tmp/x", "http://user:pass@observer", "https://observer?redirect=1"} {
		_, err := NewNodeMonitor("dev", bad, "", "")
		require.Error(t, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect/status":
			http.Redirect(w, r, "/private", http.StatusFound)
		case "/foreign/status":
			_, _ = fmt.Fprintf(w, `{"result":{"node_info":{"id":"%s","network":"other"}}}`, strings.Repeat("a", 40))
		default:
			t.Error("followed redirect or polled another network")
		}
	}))
	defer server.Close()
	m, err := NewNodeMonitor("dev", server.URL+"/redirect,"+server.URL+"/foreign", server.URL, server.URL)
	require.NoError(t, err)
	m.poll(context.Background(), time.Now())
	require.True(t, m.latest.Load().Partial)
	require.Empty(t, m.latest.Load().Nodes)
}
