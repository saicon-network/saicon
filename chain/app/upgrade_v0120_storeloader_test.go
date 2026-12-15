package app

import (
	"fmt"
	"testing"

	"cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	"github.com/stretchr/testify/require"

	selectiontypes "github.com/saicon-network/saicon/chain/x/selection/types"
)

// The v0.12.0 store loader (S11 review INT-F2). x/upgrade stops the v0.11.x
// node at the plan height h and writes upgrade-info.json into the node's home;
// the v0.12.0 binary then starts on a multistore at version h - 1 that has every
// store but x/selection's, and only its store loader adds that store. Without
// it the multistore refuses to load and the node cannot start at the upgrade
// height. The handler tests (F8) schedule the upgrade on a chain that already
// has the store, so they cannot see the loader.

// v0120UpgradeHeight is the plan height of these tests: the multistore is at
// version 2 when the node restarts.
const v0120UpgradeHeight = 3

// oldStoreNames are the IAVL stores of a v0.11.x node: every store this binary
// mounts but x/selection's.
func oldStoreNames(t *testing.T) []string {
	t.Helper()
	probe := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()})
	var names []string
	for _, k := range probe.GetStoreKeys() {
		if _, ok := k.(*storetypes.KVStoreKey); ok && k.Name() != selectiontypes.StoreKey {
			names = append(names, k.Name())
		}
	}
	require.Contains(t, names, "staking", "the probe lists the binary's stores")
	return names
}

// v0111Multistore is a v0.11.x node's database at version h - 1: the old
// stores, committed (empty) up to the block before the upgrade.
func v0111Multistore(t *testing.T, names []string) dbm.DB {
	t.Helper()
	db := dbm.NewMemDB()
	ms := rootmulti.NewStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	for _, n := range names {
		ms.MountStoreWithDB(storetypes.NewKVStoreKey(n), storetypes.StoreTypeIAVL, nil)
	}
	require.NoError(t, ms.LoadLatestVersion())
	for ms.LastCommitID().Version < v0120UpgradeHeight-1 {
		ms.Commit()
	}
	return db
}

// haltedAtV0120 is the home x/upgrade leaves at the halt: upgrade-info.json
// naming the plan (v0.12.0, or another for the control) at the test's plan
// height, written by the upgrade keeper itself.
func haltedAtV0120(t *testing.T, name string) string {
	t.Helper()
	home := t.TempDir()
	probe := New(log.NewNopLogger(), dbm.NewMemDB(), nil, true, simtestutil.AppOptionsMap{flags.FlagHome: home})
	require.NoError(t, probe.UpgradeKeeper.DumpUpgradeInfoToDisk(v0120UpgradeHeight, upgradetypes.Plan{Name: name, Height: v0120UpgradeHeight}))
	return home
}

// startNode builds the app on db with home, as the node does at start, and
// returns it, or the panic New raised while loading the multistore.
func startNode(db dbm.DB, home string) (app *App, loadErr error) {
	defer func() {
		if r := recover(); r != nil {
			app, loadErr = nil, fmt.Errorf("%v", r)
		}
	}()
	return New(log.NewNopLogger(), db, nil, true, simtestutil.AppOptionsMap{flags.FlagHome: home}), nil
}

func TestTheV0120StoreLoaderAddsTheSelectionStore(t *testing.T) {
	names := oldStoreNames(t)

	app, err := startNode(v0111Multistore(t, names), haltedAtV0120(t, UpgradeV0120))
	require.NoError(t, err, "the v0.12.0 binary starts on the halted v0.11.x node")
	cms := app.CommitMultiStore()
	require.Equal(t, int64(v0120UpgradeHeight-1), cms.LastCommitID().Version)

	// The upgrade block commits x/selection's store for the first time, at the
	// plan height, with the old stores.
	id := cms.Commit()
	require.Equal(t, int64(v0120UpgradeHeight), id.Version)
	rs, ok := cms.(*rootmulti.Store)
	require.True(t, ok, "the app's multistore is %T", cms)
	info, err := rs.GetCommitInfo(v0120UpgradeHeight)
	require.NoError(t, err)
	committed := map[string]int64{}
	for _, s := range info.StoreInfos {
		committed[s.Name] = s.CommitId.Version
	}
	require.Equal(t, int64(v0120UpgradeHeight), committed[selectiontypes.StoreKey], "x/selection's store is added at the plan height")
	for _, n := range names {
		require.Equal(t, int64(v0120UpgradeHeight), committed[n], "store %s carries on", n)
	}
}

// The premise of the test above: without an upgrade-info.json naming v0.12.0
// the same database does not load, so it is the loader that adds the store.
func TestWithoutTheV0120UpgradeInfoTheOldMultistoreDoesNotLoad(t *testing.T) {
	names := oldStoreNames(t)
	for name, home := range map[string]string{
		"no upgrade info":          t.TempDir(),
		"upgrade info for v0.11.0": haltedAtV0120(t, UpgradeV0110),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := startNode(v0111Multistore(t, names), home)
			require.ErrorContains(t, err, "new stores should be added using StoreUpgrades")
		})
	}
}
