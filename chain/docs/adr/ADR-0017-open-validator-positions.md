# ADR-0017: Open validator positions — no mandatory lock-up, exit at the epoch boundary, own stake back after 50 days

Status: **Accepted** (2026-11-19, project decision; the 50-day return of the own stake added
2026-12-03, project decision) — implemented in v0.12.0, applied by the `v0.12.0` in-place upgrade.
Amends [ADR-0012](ADR-0012-caps-and-stake-engine.md) D1 (the entry gate's reasoning) and the lock-up
row of [ADR-0013](ADR-0013-bounded-dao-authority.md) §tier 3.
Source: the application team's Validator Block specification of 16 November 2026; the parts not
adopted are not part of this chain's design. Design:
the design notes
(written for the first two decisions; §7 and the implementation section below add the third).

## Context

Up to v0.11.x every new validator's own stake was locked for 60 days (V-3,
`DefaultLockupDurationSeconds`), and a validator left the set by withdrawing its own stake:
x/staking jails a validator whose operator's delegation falls below `MinSelfDelegation`, which takes
it out of the set in the same block, at any height.

The application team's specification asks for open positions: no fixed lock, an exit only on an
explicit request, taking effect at a safe epoch boundary (T0), reward accrual stopping at T0, and
nothing happening automatically when a lock expires. The owner adopted those chain-side parts on
19 November 2026 and, on 3 December 2026, one more: the exiting operator's own stake comes back 50
days after T0, not after x/staking's 21-day unbonding. Any change to the unbonding period or to
`max_entries`, and re-entry semantics beyond today's, are not part of this decision.

## Decision

**1. No mandatory lock-up.** `MsgRegisterValidator.lockup_duration_seconds = 0` means no lock-up; a
validator created without registering gets 0. A positive value up to ten years is still accepted as a
voluntary lock and enforced exactly as before (whether voluntary locks stay is not decided). A
negative value is refused (`ErrLockupTooShort`). A lock recorded before v0.12.0 keeps its recorded
start and duration — no extension, no shortening, no migration of the clock. A pre-registration
(`BONDING`) made before v0.12.0 keeps its recorded duration and starts it at validator creation, as
before; re-creation over any other live record no longer restarts the clock.

**2. An exit is requested, and takes effect at the epoch boundary.** `MsgRequestExit{operator}` is
accepted for any live record (any status but `INACTIVE`) whose validator holds a positive own
delegation, whose own stake is not locked (refused with the unlock time), with no exit already
pending or in effect, and with room for one more unbonding entry. There is no cancellation. The
request is pending until the next x/participation epoch boundary strictly after the request height.
The epoch that closes at the boundary is scored and paid as usual; in the BeginBlock of the next
block, T0, x/stakeengine has x/validatorregistry undelegate all of the operator's own stake in one
cache context and write T0 — that block's height and time, the amount and the unbonding completion
time — on the record. x/staking takes the validator's power out in T0's EndBlock and CometBFT
applies that two blocks later, so T0 and T0 + 1 are the last blocks the validator signs. With epochs
off (`epoch_length_blocks = 0`) every block is a boundary for the requests made before it, and T0 is
the block after the request.

**3. Safety at the boundary** (tier-3 constants, not parameters). Exits are processed in order of
request height, then operator address. Deferred requests emit an event and retry at the next boundary.
From v0.13.0 the last bonded validator and the last bonded validator with consensus
power cannot leave. The first exit that removes power is exempt from the share limit.
Later powered exits wait if cumulative removals would reach one third of the consensus
power held by still-bonded validators at the start of processing. The selection mirror
includes the preceding rotation and excludes newly jailed validators from the total.
A bonded validator without a seat consumes no allowance. An empty mirror falls back
to the prior bonded-token rule.

**4. Rewards stop at T0.** The epoch that closes at the boundary, the block before T0, is paid to
the exiting validator (it was bonded and `ACTIVE` when it closed); x/rewards classifies only the
bonded set, so for later epochs the validator has no reward decision at all.

**5. Leaving is only through the request.** A withdrawal of the operator's own stake that would leave
less than `MinSelfDelegation` is refused while the record is live and no exit is effective; while an
exit is pending, every own-stake withdrawal is refused. The rule is enforced in the ante
(`OwnStakeDecorator`, which replaces the lock-up decorator, authz unwrapped and fail-closed at depth
5) and in the x/stakeengine staking hook for gov, group and ICA paths; the boundary's own
undelegation carries a context marker and passes. In T0's transactions, between the undelegation
in its BeginBlock and x/staking's EndBlock, `MsgUnjail` for the still bonded, jailed validator is
refused in the ante, and an unjail that bypassed the ante is undone by a re-jail
in x/validatorregistry's EndBlock (no slash, no halt). Until the exit's own stake is returned (§7):
the operator's `MsgCancelUnbondingDelegation` and `MsgUnjail` are refused in the ante; a delegation
from the operator to its validator is refused on every path by the registry's
`BeforeDelegationCreated` staking hook — which also refuses a cancellation through gov, group, the
ICA host or authz, since x/staking carries a cancellation out as a delegation, and leaves the
operator no self-delegation to unjail with; and a validator cannot be created again at the
operator's address. A return after that goes through x/staking's unbonding → bonded transition,
which clears the exit; a validator left with no stake at all is deleted by x/staking, and its
operator registers again. Neither the stake queue nor the delegation router (as the primary or as
overflow) places stake on a validator with an exit on its record, pending or effective.

**6. Visible state.** `ValidatorMetadata.exit` (requested height and time; effective height and time,
unbonded amount and unbonding completion time once effective; the held entry's `unbonding_id`,
`stake_return_time`, `stake_returned` and `stake_returned_time`), the `PendingExits` query
(`/saicon/chain/validatorregistry/v1/exits/pending`, processing order, paginated), the `HeldExits`
query (`/saicon/chain/validatorregistry/v1/exits/held`, CLI `held-exits`: the exits whose own stake
is still held, in return order, paginated), and the events `validator_exit_requested`,
`validator_exit_effective` (with `unbonding_id` and `stake_return_time`), `validator_exit_deferred`
(reason `last_validator`, `power_limit` or `error`), `validator_exit_enforced`,
`validator_exit_stake_returned` and `validator_exit_hold_broken`.

**7. The own stake comes back 50 days after T0** (project decision 2026-12-03). `ExitStakeReturnPeriod`
is 50 days, a tier-3 constant like §3's rules, not a parameter. The mechanism is x/staking's own hold
on an unbonding entry, not an escrow: the boundary's undelegation creates one unbonding entry, and
x/validatorregistry's `AfterUnbondingInitiated` hook, recognising the exit-in-progress marker and the
operator → validator pair, puts that entry on hold (`PutUnbondingOnHold`) and records its id and the
return time T0 + 50 days on the exit. When the entry matures at T0 + 21 days x/staking leaves it in
place. At the first block whose time is at or past the return time, x/validatorregistry's EndBlock
releases the hold (`UnbondingCanComplete`), x/staking pays the entry to the operator at once, and
`validator_exit_stake_returned` carries the amount paid. Only that entry is ever held: a delegator's
unbonding — even in the boundary block — and an operator's undelegation outside an exit are paid
after 21 days as before. An exit whose entry could not be held is not applied at that boundary
(deferred, reason `error`); an exit with no own stake left at T0 holds nothing and is recorded as
returned at T0.

Slashing stays x/staking's: a double-sign proven within the evidence window (the unbonding period,
set by the `v0.10.0` upgrade) slashes the held entry like any unbonding entry, and the slashed
balance is what comes back. The entry is created at T0, in the block whose x/staking EndBlock takes
the power out, so a double-sign in any block the validator signs with its own stake behind it, T0
and T0 + 1 included, reaches the entry (x/evidence slashes with the infraction height minus one, and
x/staking slashes the entries created at or after that height): the own stake's share falls on the
entry, and the delegators lose only theirs. x/staking keeps slashing an entry that is held even
after it matures; what ends the exposure at day 21 is x/evidence, which ignores evidence older than
the window and evidence against a validator whose own unbonding has completed (for one x/staking has
already removed by then, x/evidence v0.1.1 would fail the block; from v0.12.0 the app drops such
misbehaviour before x/evidence, DEVELOPMENT §1.4).

## What replaces ADR-0012's "entry threshold and lock-up are one gate"

ADR-0012 D1 counted only the operator's own stake toward entry because that stake was immobilised
for 60 days, so one pool of tokens could not be recycled as entry for many candidates. Without the
lock, the same stake still cannot be recycled cheaply: it leaves a validator only through an exit,
which takes that validator out of the set at a boundary, and the tokens then stay held for 50 days
before they can enter another candidate. Recycling one stake across N candidates therefore costs N
exits and N × 50 days, during which each abandoned seat stops earning. The cartel case the lock also
guarded is held by the entity registry (attestation before activation, two seats and 5% of eligible
stake per entity, ADR-0014), which did not exist when D1 was written. The entry floor (2,000 SCN of
own stake) is unchanged.

## Consequences

- A validator can leave at most one epoch after deciding to, never mid-epoch, and never by a
  withdrawal that drops it from the set at an arbitrary height; its own stake is back 50 days later.
- The 60-day locks of validators created before v0.12.0 run to their recorded expiry; their
  operators can request an exit only after it, and the 50 days then run from that exit's T0.
- An operator who wants out of a validator that is already outside the set (jailed, unbonding) also
  requests an exit and waits for one boundary; the stake is then held for 50 days like any exit's.
- A held entry occupies one of the operator's unbonding entries (`max_entries`) for 50 days rather
  than 21.
- The registry's consensus version is 2, with a no-op migration (the exit record is a new optional
  field).
- No new halting invariant. V-3's EndBlock assertion still checks the lock-up only; the own-stake
  rule above is enforced on message paths (ante and staking hooks), not by an invariant. The hold
  check (§Implementation) reports, it does not halt.

## Alternatives considered

- **Drive the exit from x/validatorregistry's own EndBlock.** It cannot read the epoch length
  without a keeper cycle (x/participation depends on the registry); x/stakeengine already holds both.
- **Carry the exit out at the boundary itself.** After x/staking's EndBlock (the first
  implementation) the entry missed the last block the validator signed; before it, the validator
  would have dropped out of the boundary epoch's score and reward. The block after the boundary has
  neither problem.
- **Let the request snapshot the boundary height.** The epoch length is a parameter and can change
  between request and boundary; reading it at the boundary is simpler and always right.
- **Keep the free full withdrawal and only add the request.** It leaves the instant, mid-epoch exit
  the specification asks to remove.
- **Hold the returned stake in a module escrow from day 21 to day 50.** It would move tokens out of
  x/staking's reach between day 21 and day 50 and need its own slashing, accounting and genesis; the
  hold keeps the stake an ordinary, slashable unbonding entry until it is paid.
- **Raise x/staking's `unbonding_time` to 50 days.** It would lengthen every delegator's unbonding
  too, and the evidence window with it; the decision concerns the exiting operator only.

## Implementation (S11)

Built in v0.12.0 (`x/validatorregistry` `keeper/exit_stake.go`, `keeper/exits.go`, `keeper/hooks.go`,
`ante/own_stake.go`; `x/stakeengine` `keeper/abci.go`; `x/delegationrouter` `keeper/route.go`).
Rulings made while building it:

- **T0 is the block after the boundary.** The first implementation undelegated in x/stakeengine's
  EndBlock at the boundary, after x/staking's EndBlock, so x/staking took the power out one block
  later and the validator signed two more blocks while the entry's creation height preceded the
  second; a double-sign there missed the entry, and the own stake's share of the slash was burned
  from the delegators. In the next block's BeginBlock the entry and the power's removal fall in the
  same block, whatever order the EndBlockers run in or whichever module returns the validator
  updates. Running it before x/staking's EndBlock at the boundary instead would have dropped the
  validator from the boundary epoch's score and reward, which x/participation and x/rewards compute
  from the bonded set after x/staking's EndBlock. T0's height, time, entry and return time are all
  one block later than the boundary's; the safety rule reads the bonded set in that BeginBlock, after
  x/evidence and x/slashing, so a validator they jailed there no longer counts — the more
  conservative reading. The boundary is recomputed from the epoch length in force at T0, so an
  upgrade handler that changes the length in exactly that block can shift it either way: the exits
  wait one more epoch, or they are carried out at a height x/participation did not close as a
  boundary, and the exiting validator then has no decision for that partial epoch. No funds move
  wrongly; a governance change cannot cause it (x/gov's EndBlock runs before x/participation's, so
  both read the same length), and no exit can be pending on the v0.11.x state the v0.12.0 upgrade
  starts from.
- **The caps recomputed at the boundary count the leaving own stake.** That boundary's EWMA sample of
  bonded tokens is taken one block before the exit, as for any stake undelegated in the first block
  of an epoch; the next sample drops it. The queue fills the room the exit frees from T0 on, and
  never fills the exiting validator.
- **Release time.** The stake comes back at the first block at or past both the return time and the
  entry's maturity. They differ only if governance raised `unbonding_time` above 50 days; the stake
  is then never released before x/staking would have paid it.
- **Restart safety.** x/staking's genesis keeps each entry's unbonding id and hold count but neither
  the id → entry index nor the id counter, so after a zero-height export and import the index is
  missing and the id may be reused. The release finds the held entry in the operator's own unbonding
  (not through the index) and, when the index is missing or the id is reused, indexes the entry
  again under a fresh id before releasing it in the same call. An exit applied after the restart can
  get the id of an older own entry of the same operator; the hold hook then gives the new entry a
  fresh id before holding it, since x/staking holds the first entry with an id and the exit would
  otherwise be deferred at every boundary until the older entry matured. Since v0.13.0 the epoch counter
  survives the restart. A pending request still waits for its recorded height to pass.
- **The hold check (invariant V-18) reports, it does not halt.** "An exit's own stake is never released before its
  return time" is checked in every EndBlock; a break is logged and emitted as
  `validator_exit_hold_broken`. No known path breaks it (the ante and the delegation hook refuse a
  cancellation on every path; a slash reduces the entry and keeps the hold). A break would be a defect
  whose harm is bounded to one operator receiving its own stake early, and a halt would stop the
  network over it. The release itself never halts either: a failed return is logged and retried at the
  next block.
- **The delegation hook.** The ante-only cancel guard of the first implementation left a path through
  gov, group or the ICA host (a delegation, an unjail and a cancellation in one block) that would turn
  50 days back into 21. The operator's delegation to its own exited validator is refused in
  `BeforeDelegationCreated` while the stake is held; it has no use then, since the validator cannot
  return before the stake does.
- **No way back while held.** A governance unjail is not activated while the stake is held (the
  bond hook neither clears the exit nor activates the record, and the EndBlock backstop jails the
  validator again), and creating a validator again at the operator's address is refused.
- **Router.** A validator with an exit on its record is refused as the primary and skipped as
  overflow.
- **State.** The new `HeldExits` query sits beside `PendingExits` rather than widening it, so each
  keeps one order (processing order and return order).
