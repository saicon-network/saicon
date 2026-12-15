package app

import (
	"bytes"
	"encoding/binary"
	"sync/atomic"
	"testing"
	"time"

	"cosmossdk.io/log"
	snapshottypes "cosmossdk.io/store/snapshots/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client/flags"
	simtestutil "github.com/cosmos/cosmos-sdk/testutil/sims"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	protoio "github.com/cosmos/gogoproto/io"
	"github.com/stretchr/testify/require"
)

// A restored store can have the right root hash but an empty staking index.
// Check validator reads and the first signed block against an uninterrupted app.
func TestStateSyncStakingAfterRestore(t *testing.T) {
	source := newTestChain(t, withDoubleSignReady())
	// Cross IAVL's 10,000-node import batch boundary in x/staking. Each extra
	// leaf adds one branch and one leaf under an unused key prefix.
	store := source.ctx().KVStore(source.app.GetKey(stakingtypes.StoreKey))
	for i := uint32(0); i < 5000; i++ {
		store.Set(binary.BigEndian.AppendUint32([]byte{0xff}, i), []byte{1})
	}
	source.nextBlock(time.Second)
	var snapshot bytes.Buffer
	height := uint64(source.height)
	require.NoError(t, source.app.CommitMultiStore().Snapshot(height, protoio.NewDelimitedWriter(&snapshot)))
	db, err := dbm.NewGoLevelDB("state", t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	var delayed atomic.Bool
	restored := *source
	restored.app = New(log.NewNopLogger(), slowImportDB{db, &delayed}, nil, true,
		simtestutil.AppOptionsMap{flags.FlagHome: t.TempDir()}, baseapp.SetChainID(testChainID), baseapp.SetIAVLDisableFastNode(false))
	_, err = restored.app.CommitMultiStore().Restore(height, snapshottypes.CurrentFormat, protoio.NewDelimitedReader(&snapshot, snapshot.Len()))
	require.NoError(t, err)
	require.True(t, delayed.Load(), "expected a multi-batch import")
	require.Equal(t, source.app.LastCommitID(), restored.app.LastCommitID())
	for _, val := range restored.vals {
		_, err := restored.app.StakingKeeper.GetValidator(restored.ctx(), val.val)
		require.NoError(t, err)
	}
	// Both harnesses derive the next commit from the same bonded set.
	restored.comet = nil
	source.comet = nil
	commit, _ := restored.lastCommit()
	require.Len(t, commit.Votes, len(restored.vals))
	source.nextBlock(time.Second)
	restored.nextBlock(time.Second)
	require.Equal(t, source.app.LastCommitID(), restored.app.LastCommitID())
}

// Force the importer's asynchronous batch to finish after the final batch
// would otherwise be published, without relying on the speed of the disk.
type slowImportDB struct {
	dbm.DB
	delayed *atomic.Bool
}
type slowImportBatch struct {
	dbm.Batch
	delayed *atomic.Bool
}

func (db slowImportDB) NewBatch() dbm.Batch {
	return slowImportBatch{db.DB.NewBatch(), db.delayed}
}

func (b slowImportBatch) Write() error {
	if n, err := b.GetByteSize(); err == nil && n > 100000 {
		b.delayed.Store(true)
		time.Sleep(100 * time.Millisecond)
	}
	return b.Batch.Write()
}
