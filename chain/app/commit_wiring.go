package app

import (
	"context"
	"errors"
	"strconv"

	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/distribution"
	distrkeeper "github.com/cosmos/cosmos-sdk/x/distribution/keeper"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	"github.com/cosmos/cosmos-sdk/x/slashing"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// A long block interval or repeated selection failures can leave votes
// in the previous commit after staking removed the validator. Keep the
// original commit intact for every other module, including participation.
func presentVotes(ctx sdk.Context, staking evidenceValidatorReader, report bool) ([]abci.VoteInfo, int64, error) {
	votes := ctx.VoteInfos()
	var kept []abci.VoteInfo
	var total int64
	for i, v := range votes {
		total += v.Validator.Power
		addr := sdk.ConsAddress(v.Validator.Address)
		_, err := staking.GetValidatorByConsAddr(ctx, addr)
		if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
			if kept == nil {
				kept = make([]abci.VoteInfo, i, len(votes))
				copy(kept, votes[:i])
			}
			if report {
				ctx.EventManager().EmitEvent(sdk.NewEvent("removed_validator_vote",
					sdk.NewAttribute("consensus_address", addr.String()),
					sdk.NewAttribute("power", strconv.FormatInt(v.Validator.Power, 10))))
			}
			continue
		}
		if err != nil {
			return nil, 0, err
		}
		if kept != nil {
			kept = append(kept, v)
		}
	}
	if kept == nil {
		kept = votes
	}
	return kept, total, nil
}

type commitDistribution struct {
	distribution.AppModule
	staking evidenceValidatorReader
	keeper  distrkeeper.Keeper
}

func (m commitDistribution) BeginBlock(ctx context.Context) error {
	c := sdk.UnwrapSDKContext(ctx)
	if c.BlockHeight() <= 1 {
		return m.AppModule.BeginBlock(ctx)
	}
	kept, total, err := presentVotes(c, m.staking, true)
	if err != nil {
		return err
	}
	if len(kept) == len(c.VoteInfos()) {
		return m.AppModule.BeginBlock(ctx)
	}
	// Match SDK v0.53.8 distribution/keeper/abci.go, with the original
	// denominator. AllocateTokens credits the tax, rounding remainder and
	// unpayable share to the community pool. SAICON uses the internal pool.
	if err := m.keeper.AllocateTokens(c, total, kept); err != nil {
		return err
	}
	return m.keeper.SetPreviousProposerConsAddr(c, c.BlockHeader().ProposerAddress)
}

type commitSlashing struct {
	slashing.AppModule
	staking evidenceValidatorReader
}

func (m commitSlashing) BeginBlock(ctx context.Context) error {
	c := sdk.UnwrapSDKContext(ctx)
	kept, _, err := presentVotes(c, m.staking, false)
	if err != nil {
		return err
	}
	return m.AppModule.BeginBlock(c.WithVoteInfos(kept))
}

func (app *App) wrapCommitReaders() {
	modules := app.ModuleManager.Modules
	modules[distrtypes.ModuleName] = commitDistribution{modules[distrtypes.ModuleName].(distribution.AppModule), app.StakingKeeper, app.DistrKeeper}
	modules[slashingtypes.ModuleName] = commitSlashing{modules[slashingtypes.ModuleName].(slashing.AppModule), app.StakingKeeper}
}
