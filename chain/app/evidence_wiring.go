package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"cosmossdk.io/core/comet"
	"cosmossdk.io/x/evidence"
	evidencetypes "cosmossdk.io/x/evidence/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// Event emitted for each misbehaviour item x/evidence's BeginBlock does not
// see because x/staking no longer holds its validator (v0.12.0).
const (
	EventTypeMisbehaviorDropped     = "misbehavior_dropped"
	AttributeKeyConsensusAddress    = "consensus_address"
	AttributeKeyInfractionHeight    = "infraction_height"
	AttributeKeyDropReason          = "reason"
	dropReasonValidatorNotInStaking = "no validator in x/staking holds this consensus address"
)

// evidenceValidatorReader is the x/staking lookup the filter makes, the same
// one x/evidence's handler makes first.
type evidenceValidatorReader interface {
	GetValidatorByConsAddr(ctx context.Context, consAddr sdk.ConsAddress) (stakingtypes.Validator, error)
}

// evidenceBeginBlockFilter is x/evidence's module with its BeginBlock wrapped
// (v0.12.0). Every other method is x/evidence's.
//
// x/evidence v0.1.1 looks each equivocation's validator up in x/staking and
// returns the lookup's error, and its BeginBlock passes that error on, so
// misbehaviour against a validator x/staking has removed fails FinalizeBlock and
// halts every node. x/staking removes a validator with no delegations once its
// unbonding completes, 21 days (max_age_duration) after the block that took its
// power out, so evidence for the last block it signed stays inside the
// duration limit for one block after the removal, whatever the block interval.
// And CometBFT keeps evidence while it is within max_age_num_blocks OR
// max_age_duration, so the block limit can outlive the validator for longer
// whenever the average block interval, halts included, is above the 6 s the
// limit is sized for. The filter drops such items, logs each at
// error level and emits misbehavior_dropped, and hands the rest to x/evidence
// unchanged and in order. Dropping matches x/evidence's own rule: it already
// ignores misbehaviour against a validator that exists and is unbonded.
//
// Replay safety: before v0.12.0 every block carrying such an item halted the
// chain. CometBFT stores a block before it applies it, so the halting block
// itself may be in the block store, but no node ever applied it or produced an
// app hash for it, so no applied block contains such an item; a block without
// one reaches x/evidence with the context it always had. The filter changes no
// applied block's result.
type evidenceBeginBlockFilter struct {
	evidence.AppModule
	staking evidenceValidatorReader
}

// BeginBlock drops the misbehaviour whose validator x/staking does not hold
// and runs x/evidence's BeginBlock. With nothing dropped it runs on the
// original context, so the block's result is what x/evidence alone gives. Any
// lookup error other than "not found" is returned, as x/evidence returns it.
func (f evidenceBeginBlockFilter) BeginBlock(ctx context.Context) error {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	info := sdkCtx.CometInfo()
	if info == nil || info.GetEvidence() == nil {
		return f.AppModule.BeginBlock(ctx)
	}
	list := info.GetEvidence()
	kept := make(evidenceList, 0, list.Len())
	dropped := 0
	for i := 0; i < list.Len(); i++ {
		e := list.Get(i)
		switch e.Type() {
		case comet.DuplicateVote, comet.LightClientAttack:
		default:
			// x/evidence logs and ignores other types; it makes no lookup.
			kept = append(kept, e)
			continue
		}
		cons := sdk.ConsAddress(e.Validator().Address())
		_, err := f.staking.GetValidatorByConsAddr(ctx, cons)
		if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			dropped++
			sdkCtx.Logger().Error("evidence: misbehaviour against a validator x/staking does not hold is dropped",
				"module", "x/"+evidencetypes.ModuleName,
				"consensus_address", cons.String(),
				"infraction_height", e.Height(),
				"type", int32(e.Type()))
			sdkCtx.EventManager().EmitEvent(sdk.NewEvent(EventTypeMisbehaviorDropped,
				sdk.NewAttribute(AttributeKeyConsensusAddress, cons.String()),
				sdk.NewAttribute(AttributeKeyInfractionHeight, strconv.FormatInt(e.Height(), 10)),
				sdk.NewAttribute(AttributeKeyDropReason, dropReasonValidatorNotInStaking),
			))
			continue
		}
		if err != nil {
			return err
		}
		kept = append(kept, e)
	}
	if dropped == 0 {
		return f.AppModule.BeginBlock(ctx)
	}
	return f.AppModule.BeginBlock(sdkCtx.WithCometInfo(filteredBlockInfo{BlockInfo: info, evidence: kept}))
}

// filteredBlockInfo is a block's CometBFT info with another misbehaviour list.
type filteredBlockInfo struct {
	comet.BlockInfo
	evidence evidenceList
}

func (b filteredBlockInfo) GetEvidence() comet.EvidenceList { return b.evidence }

type evidenceList []comet.Evidence

func (l evidenceList) Len() int                 { return len(l) }
func (l evidenceList) Get(i int) comet.Evidence { return l[i] }

// wrapEvidenceBeginBlock replaces x/evidence's module in the manager with the
// filter. The manager looks the module up at every BeginBlock, so the
// replacement holds for every block. It panics if x/evidence is not the SDK
// module, since the chain would then run without the filter.
func wrapEvidenceBeginBlock(mm *module.Manager, staking evidenceValidatorReader) {
	m, ok := mm.Modules[evidencetypes.ModuleName].(evidence.AppModule)
	if !ok {
		panic(fmt.Sprintf("x/evidence module has unexpected type %T", mm.Modules[evidencetypes.ModuleName]))
	}
	mm.Modules[evidencetypes.ModuleName] = evidenceBeginBlockFilter{AppModule: m, staking: staking}
}
