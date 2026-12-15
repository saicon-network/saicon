package app

import (
	"context"
	"fmt"
	"reflect"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	"github.com/cosmos/cosmos-sdk/x/staking"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"

	selectionkeeper "github.com/saicon-network/saicon/chain/x/selection/keeper"
)

// stakingEndBlockRecorder is x/staking's module with its EndBlock wrapped
// (S11 design R4): x/staking runs unchanged, its validator updates are
// written into x/selection's stock-power history, and none is returned. The
// module manager takes validator updates from one module only, and from
// v0.12.0 that module is x/selection. Every other method is x/staking's.
type stakingEndBlockRecorder struct {
	staking.AppModule
	ledger selectionkeeper.Ledger
}

// EndBlock runs x/staking's EndBlock and records its updates. An error from
// x/staking is returned as before. The record is written in a cache context:
// a failure or a panic while recording discards it whole and is logged, since
// the history only serves slashing amounts and must never halt the chain.
func (r stakingEndBlockRecorder) EndBlock(ctx context.Context) ([]abci.ValidatorUpdate, error) {
	updates, err := r.AppModule.EndBlock(ctx)
	if err != nil {
		return nil, err
	}
	if err := recordStock(sdk.UnwrapSDKContext(ctx), r.ledger, updates); err != nil {
		sdk.UnwrapSDKContext(ctx).Logger().Error("selection: stock updates not recorded", "err", err)
	}
	return nil, nil
}

// recordStock writes the stock updates in a cache context, kept only if
// nothing failed or panicked.
func recordStock(ctx sdk.Context, ledger selectionkeeper.Ledger, updates []abci.ValidatorUpdate) (err error) {
	cctx, write := ctx.CacheContext()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	if err := ledger.RecordStockUpdates(cctx, updates); err != nil {
		return err
	}
	write()
	return nil
}

// wrapStakingEndBlock replaces x/staking's module in the manager with the
// recorder. The manager looks the module up at every EndBlock, so the
// replacement holds for every block. It panics if x/staking is not the SDK
// module: without the wrapper the manager would get updates from two modules
// and halt the chain at the first block.
func wrapStakingEndBlock(mm *module.Manager, ledger selectionkeeper.Ledger) {
	m, ok := mm.Modules[stakingtypes.ModuleName].(staking.AppModule)
	if !ok {
		panic(fmt.Sprintf("x/staking module has unexpected type %T", mm.Modules[stakingtypes.ModuleName]))
	}
	mm.Modules[stakingtypes.ModuleName] = stakingEndBlockRecorder{AppModule: m, ledger: ledger}
}

// typeName is depinject's name for a type: its package path, a slash, and the
// type as Go prints it.
func typeName(t reflect.Type) string {
	return t.PkgPath() + "/" + t.String()
}
