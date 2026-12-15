package chain

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// NodeMonitor only serves snapshots. Public requests cannot trigger RPC reads.
type NodeMonitor struct {
	sources []string
	network string
	salt    [32]byte
	rpc     *RPC
	rest    *REST
	latest  atomic.Pointer[nodeSnapshot]
	remote  *receiver
}

type nodeSnapshot struct {
	sampled time.Time
	Nodes   []nodeRow `json:"nodes"`
	Tip     int64     `json:"tip,omitempty"`
	Partial bool      `json:"partial"`
	Old     bool      `json:"old"`
}

type nodeRow struct {
	ID        string `json:"id"`
	Connected bool   `json:"connected"`
	Age       int    `json:"age"`
	Block     int64  `json:"block,omitempty"`
	Round     int64  `json:"round,omitempty"`
	Catching  *bool  `json:"catching_up,omitempty"`
	Active    *bool  `json:"active,omitempty"`
	Registry  string `json:"registry,omitempty"`
	Operator  string `json:"operator,omitempty"`
	seen      time.Time
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func NewNodeMonitor(network, sources, rpcURL, restURL string) (*NodeMonitor, error) {
	m := &NodeMonitor{network: network, rpc: NewRPC(rpcURL), rest: NewREST(restURL)}
	m.rpc.c.CheckRedirect = noRedirect
	m.rest.c.CheckRedirect = noRedirect
	rand.Read(m.salt[:])
	seen := map[string]bool{}
	for _, raw := range strings.Split(sources, ",") {
		raw = strings.TrimRight(strings.TrimSpace(raw), "/")
		if seen[raw] {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(m.sources) >= 8 {
			return nil, errors.New("invalid INDEXER_NODE_SOURCES")
		}
		seen[raw] = true
		m.sources = append(m.sources, raw)
	}
	return m, nil
}

type identity struct {
	ID      string `json:"id"`
	Network string `json:"network"`
}

var validID = regexp.MustCompile("^[a-f0-9]{40}$")
var validOperator = regexp.MustCompile("^saiconvaloper1[qpzry9x8gf2tvdw0s3jn54khce6mua7l]{38}$")

type observation struct {
	id, key   string
	block     int64
	blockTime time.Time
	sampled   time.Time
	catching  *bool
	rounds    map[string]int64
	partial   bool
}

var observerClient = &http.Client{Timeout: 3 * time.Second, CheckRedirect: noRedirect}

func observeRPC[T any](ctx context.Context, endpoint string, result *T) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	res, err := observerClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return false
	}
	const limit = 4 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	var body struct {
		Result *T `json:"result"`
	}
	if err != nil || len(b) > limit || json.Unmarshal(b, &body) != nil || body.Result == nil {
		return false
	}
	*result = *body.Result
	return true
}

func observeStatus(ctx context.Context, base, network string) observation {
	var status struct {
		Node identity `json:"node_info"`
		Sync struct {
			Height   int64     `json:"latest_block_height,string"`
			Time     time.Time `json:"latest_block_time"`
			Catching *bool     `json:"catching_up"`
		} `json:"sync_info"`
		Validator struct {
			Address string
			Key     struct{ Type, Value string } `json:"pub_key"`
		} `json:"validator_info"`
	}
	if !observeRPC(ctx, base+"/status", &status) || status.Node.Network != network || !validID.MatchString(status.Node.ID) || status.Sync.Height < 0 {
		return observation{partial: true}
	}
	id := fingerprint(status.Node.ID)
	o := observation{id: id, block: status.Sync.Height, blockTime: status.Sync.Time, catching: status.Sync.Catching, rounds: map[string]int64{id: 0}}
	k := status.Validator.Key
	raw, err := base64.StdEncoding.DecodeString(k.Value)
	addr, _ := ConsAddrFromPubKey(k.Value)
	if err == nil && len(raw) == 32 && k.Type == "tendermint/PubKeyEd25519" && addr == status.Validator.Address {
		o.key = fingerprint(k.Value)
	}

	return o
}

func (m *NodeMonitor) observe(ctx context.Context, base string) observation {
	o := observeStatus(ctx, base, m.network)
	if o.id == "" {
		return o
	}
	var net struct {
		Peers []struct {
			Node identity `json:"node_info"`
		}
	}
	if !observeRPC(ctx, base+"/net_info", &net) {
		o.partial = true
		return o
	}
	for _, p := range net.Peers {
		if validID.MatchString(p.Node.ID) && p.Node.Network == m.network {
			o.rounds[fingerprint(p.Node.ID)] = 0
		}
	}
	// CometBFT 0.38: peer_state.round_state.height is not a commit.
	type round struct {
		Height int64 `json:"height,string"`
	}
	var dump struct {
		Round round `json:"round_state"`
		Peers []struct {
			Address string `json:"node_address"`
			State   struct {
				Round round `json:"round_state"`
			} `json:"peer_state"`
		}
	}
	if !observeRPC(ctx, base+"/dump_consensus_state", &dump) {
		o.partial = true
		return o
	}
	o.rounds[o.id] = max(0, dump.Round.Height)
	for _, p := range dump.Peers {
		rawID, _, ok := strings.Cut(p.Address, "@")
		id := fingerprint(rawID)
		if _, connected := o.rounds[id]; ok && connected && id != o.id {
			o.rounds[id] = max(0, p.State.Round.Height)
		}
	}
	return o
}

func (m *NodeMonitor) alias(id string) string {
	h := hmac.New(sha256.New, m.salt[:])
	h.Write([]byte(id))
	return hex.EncodeToString(h.Sum(nil)[:6])
}

func (m *NodeMonitor) poll(ctx context.Context, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	count := len(m.sources)
	if m.remote != nil {
		count++
	}
	results := make(chan observation, count)
	for _, base := range m.sources {
		go func() { results <- m.observe(ctx, base) }()
	}
	if m.remote != nil {
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		results <- m.remote.waitForSample(wait, now)
		stop()
	}
	s := &nodeSnapshot{sampled: now, Nodes: []nodeRow{}}
	rows := map[string]*nodeRow{}
	direct := map[string]observation{}
	conflicts := map[string]bool{}
	for range count {
		o := <-results
		s.Partial = s.Partial || o.partial
		if o.id == "" {
			continue
		}
		if prior, ok := direct[o.id]; ok && prior.key != o.key {
			conflicts[o.id] = true
			s.Partial = true
		}
		if prior, ok := direct[o.id]; !ok || prior.block < o.block {
			direct[o.id] = o
		}
		for id, r := range o.rounds {
			if rows[id] == nil {
				rows[id] = &nodeRow{ID: m.alias(id), Connected: true, seen: now}
			}
			rows[id].Round = max(rows[id].Round, r)
		}
	}
	var tipTime time.Time
	owners := map[string]string{}
	for id, o := range direct {
		// Different P2P identities claiming the same key are ambiguous.
		if o.key != "" {
			if prior, ok := owners[o.key]; ok {
				conflicts[id], conflicts[prior] = true, true
				s.Partial = true
			}
			owners[o.key] = id
		}
		if r := o.rounds[id]; r > 0 {
			rows[id].Round = r
		}
		if !o.sampled.IsZero() {
			rows[id].seen = o.sampled
		}
		rows[id].Block = o.block
		rows[id].Catching = o.catching
		if o.block > s.Tip || (o.block == s.Tip && o.blockTime.After(tipTime)) {
			s.Tip = o.block
			tipTime = o.blockTime
		}
	}
	if s.Tip > 0 {
		s.Old = now.Sub(tipTime) > time.Minute || tipTime.After(now.Add(time.Minute))
		if len(owners) > 0 {
			m.roles(ctx, s, direct, conflicts, rows)
		}
	}
	current := map[string]bool{}
	for _, r := range rows {
		s.Nodes = append(s.Nodes, *r)
		current[r.ID] = true
	}
	if prev := m.latest.Load(); prev != nil {
		for _, r := range prev.Nodes {
			if !current[r.ID] && now.Sub(r.seen) < 5*time.Minute && len(s.Nodes) < 4096 {
				s.Nodes = append(s.Nodes, nodeRow{ID: r.ID, seen: r.seen})
			}
		}
	}
	sort.Slice(s.Nodes, func(i, j int) bool {
		a, b := s.Nodes[i], s.Nodes[j]
		if a.Connected != b.Connected {
			return a.Connected
		}
		return a.ID < b.ID
	})
	m.latest.Store(s)
}

// Only a configured observer can bind its own P2P identity to a consensus key.
// Join the active set and staking records at the same committed height.
func (m *NodeMonitor) roles(ctx context.Context, s *nodeSnapshot, direct map[string]observation, conflicts map[string]bool, rows map[string]*nodeRow) {
	set, err := m.rpc.ValidatorSetAt(ctx, s.Tip)
	if err != nil {
		s.Partial = true
		return
	}
	keys := map[string]bool{}
	for _, v := range set {
		addr, err := ConsAddrFromPubKey(v.PubKey)
		raw, decodeErr := base64.StdEncoding.DecodeString(v.PubKey)
		if err != nil || decodeErr != nil || len(raw) != 32 || addr != v.Address || v.VotingPower <= 0 {
			s.Partial = true
			return
		}
		keys[fingerprint(v.PubKey)] = true
	}
	vals, err := m.rest.ValidatorsAt(ctx, s.Tip)
	if err != nil {
		s.Partial = true
	}
	ops := map[string]string{}
	for _, v := range vals {
		if _, duplicate := ops[fingerprint(v.ConsensusPubKey)]; duplicate || !validOperator.MatchString(v.Operator) {
			ops[fingerprint(v.ConsensusPubKey)] = ""
		} else {
			ops[fingerprint(v.ConsensusPubKey)] = v.Operator
		}
	}
	// Registry activation is separate from membership in consensus.
	// Registry and staking use account and operator encodings of the same bytes.
	registry := map[string]string{}
	if err == nil && len(ops) > 0 {
		entries, readErr := m.rest.RegistryValidatorsAt(ctx, s.Tip)
		if readErr != nil {
			s.Partial = true
		} else {
			for _, entry := range entries {
				k, keyErr := AddrKey(entry.Operator)
				if keyErr != nil {
					continue
				}
				switch entry.Status {
				case "STATUS_ACTIVE":
					registry[k] = "active"
				case "STATUS_BONDING":
					registry[k] = "bonding"
				}
			}
		}
	}
	for id, o := range direct {
		if o.key == "" || conflicts[id] {
			continue
		}
		active := keys[o.key]
		rows[id].Active = &active
		if active && err == nil {
			rows[id].Operator = ops[o.key]
			if k, keyErr := AddrKey(rows[id].Operator); keyErr == nil {
				rows[id].Registry = registry[k]
			}
		}
	}
}

func (m *NodeMonitor) Run(ctx context.Context) {
	for {
		m.poll(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(untilCycle()):
		}
	}
}

func (m *NodeMonitor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s := m.latest.Load()
	if s == nil || time.Since(s.sampled) > 45*time.Second {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	out := *s
	out.Nodes = make([]nodeRow, len(s.Nodes))
	for i, n := range s.Nodes {
		n.Age = int(time.Since(n.seen).Seconds())
		out.Nodes[i] = n
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
