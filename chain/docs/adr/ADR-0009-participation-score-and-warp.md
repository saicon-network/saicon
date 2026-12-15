# ADR-0009: Multi-signal Participation Score and the WARP reputation engine

Status: **Proposed** (2026-07-28). The parameter values recorded here are the adopted
**Validator Parameter Decision Register v1.0** baseline (2026-07-24 —
[DEVELOPMENT.md](../DEVELOPMENT.md) §2.2, lines 95–106; §3.1, lines 234–241); the engine is
unbuilt (roadmap Q4 2026 → v0.3, §4 line 334) and the *Open questions* below are genuinely
undecided, so the ADR as a whole is **not** accepted. Acceptance requires closing them.
*2026-11-24:* the WARP engine of §2 is built (S10) on an uptime-only PS — see
[Implementation (S10)](#implementation-s10-november-2026). The status stays Proposed:
BlockQuality, Governance and the outage freeze are still open.
*2026-12-03:* PS v2 is built (S11, ships with the v0.12.0 upgrade) — see
[Implementation (S11)](#implementation-s11-december-2026). It closes open questions 1–3 with
the rulings recorded there; 4 and 5 were ruled in S10. The status stays Proposed: question 6
(threshold 65 and initial 80) is asserted until B2, and every value here is a DevNet baseline.
Related: [ADR-0007](ADR-0007-onchain-offchain-contract-cost-split.md) (where computation runs),
ADR-0008 (VP + selection — the consumer of WARP), ADR-0010 (slashing, **V-8 revision**),
ADR-0013 (bounded DAO authority).

## Context

`x/participation` ships a **single-signal** Participation Score: `computed_score =
uptimeWeight · uptime`, with `uptimeWeight = 1.0`
(`chain/x/participation/keeper/epoch.go:18`, `:118`) and `uptime = signed/(signed+missed)` over
per-epoch precommit counters (`chain/x/participation/keeper/signing.go:17-53`, `:72-106`). PS
feeds EP, EP gates rewards (V-2). That is enough to demonstrate the PoP cycle and nothing more:

- **Precommit uptime alone is cheap to fake.** A node can sign every block while contributing
  nothing else — no proposals of usable quality, no governance presence. Stage 1 of the
  calibration program measured the consequence directly: under the v1 smoothing settings,
  **43.8%** of *selective-participation* validators (high uptime, otherwise passive) were
  falsely accepted, and **2.67%** of plainly weak validators (DEVELOPMENT.md §3.2, line 270).
- **A raw per-epoch score is too noisy to gate consensus seats.** One bad day should not evict
  a good validator; one good day should not rehabilitate a bad one. v1 proposed a symmetric
  EMA (α ≈ 0.3) — symmetric smoothing gives an attacker the same recovery speed as an honest
  operator, which is exactly the wrong incentive.
- **The v1 four-signal split was superseded.** v1 specified `0.45/0.25/0.20/0.10`; the Register
  replaced it with a three-signal split (DEVELOPMENT.md §2.11, lines 205–206).

Reputation is also load-bearing beyond rewards: the Register makes WARP a factor of voting
power (`VP = min(bonded, cap) · WARP/100 · C`, §2.3 line 113) and the eligibility predicate of
the active-set pool (§3.1 line 247). This ADR owns **producing** PS and WARP; ADR-0008 owns
consuming them.

## Decision

### 1. Participation Score (per epoch, raw)

```text
PS = 0.50·Uptime + 0.35·BlockQuality + 0.15·Governance        each signal normalized 0–100
```

- Weights **0.50 / 0.35 / 0.15**, scale **0–100**, computed once per block-based epoch
  (§2.1 lines 91–93 — epoch is a fixed block count, never wall-clock).
- Supersedes the v1 four-signal `0.45/0.25/0.20/0.10` (§2.11 line 205).
- Compliance, anti-cartel and green are **not** PS signals — they are separate layers
  (§2.0 line 87). PS measures participation quality only.

### 2. WARP — asymmetric smoother

```text
PS <  WARP :  WARP ← WARP − 0.65·(WARP − PS)      fast fall
PS ≥  WARP :  WARP ← WARP + 0.10·(PS − WARP)      slow recovery
eligible ⇔ WARP ≥ 65 ;  a new validator starts at WARP = 80
```

The asymmetry **is** the decision, not an implementation detail. A symmetric filter treats
losing and regaining standing as equally expensive; SAICON wants reputation to be **cheap to
lose and expensive to regain**, so that a validator's rational strategy is continuous
participation rather than periodic minimum-effort recovery. The 0.65/0.10 pair was the single
Pareto point of Stage 1 (384 weight×speed combinations → 44 admissible → 1 selected).

### 3. Telemetry policy

- A **confirmed network-wide outage freezes WARP** — no update at all, in either direction.
  Punishing every validator for an event none of them caused is a false positive that the
  protocol must not produce (Stage 7's `global_outage` scenario passed with **0% false
  exclusion** of good validators, §3.3 line 289).
- The **first** epoch with missing telemetry gets **grace** (treated as no evidence, not as
  bad evidence). **Continued** missing telemetry scores **0** — silence must not be a cheaper
  strategy than reporting.

### 4. Governance surface

PS weights and WARP parameters are DAO-tunable **within bounds** and versioned; the DAO may not
bypass or disable the participation layer (§2.10 lines 197–199, ADR-0013). Today
`x/participation` Params carry only `epoch_length_blocks` and `ep_decay`
(`chain/proto/chain/participation/v1/params.proto:15-20`), so this ADR implies a Params
extension, not just new keeper code.

## Calibration basis — and what it does not prove

| Claim | Evidence | Strength |
|---|---|---|
| 0.65/0.10 beats 0.8/0.2 | selective-participation false acceptance **43.8% → 0%**, weak **2.67% → 0%**, WARP volatility **0.359 → 0.189** (Stage 1, §3.2 line 270) | measured (synthetic behaviour, real balances) |
| Cost of the asymmetry | recovery after a 3-day outage **3 → 10 epochs** (§2.2 line 104) | measured; see the recomputation below |
| Weight **0.15** on governance | *none recorded* — "re-included with no recorded justification" (§3.4 line 304) | **asserted** |
| Initial value **80** | **outside the swept space**; adopted as baseline anyway (§2.2 lines 105–106) | **asserted** |
| Threshold **65** | Register value; no sweep recorded next to it | **asserted** |

The whole program used **synthetic validator behaviour over real stake balances** and, in its
own words, "validates declared formulas and scenarios, not the correctness of production
implementation code" (§3.4 lines 313–316). Every value here is a **DevNet/TestNet baseline**.
🔒 **B2** (§5 line 368) requires a rerun over **≥90–180 real daily epochs** with measured
false-exclusion before these numbers may gate MainNet payouts.

Recomputing the published cost directly from the adopted formula: three
consecutive epochs at PS = 0 take WARP from 80/95/100 down to **3.4 / 4.1 / 4.3**, and exactly
**10** epochs at PS = 100 are then needed to cross 65 again — the "10" reproduces. The
comparator "3" does **not** reproduce under the same assumptions (the 0.8/0.2 pair yields 5),
so treat *3 → 10* as directional and **10** as the load-bearing figure.

## Open questions (must be closed before this ADR can be accepted)

1. **BlockQuality is a name, not a definition.** Neither the Register nor the studies specify
   what is measured. Options: (a) proposer-turn success — proposed/expected turns, derivable
   in consensus from ABCI data; (b) precommit timeliness/latency, which is *not* deterministic
   across nodes and cannot be computed in consensus; (c) an off-chain telemetry composite.
   **Recommendation:** v1 = (a), strictly in-consensus and deterministic; anything needing
   telemetry enters only through the Tier-1 anchored path of ADR-0007.
2. **Governance signal has no data source.** SDK v0.53.6 `x/gov` **deletes votes at tally**
   (`x/gov/keeper/tally.go:94`, `x/gov/keeper/vote.go:63`), so per-epoch participation cannot
   be reconstructed after the fact. Options: record voters at vote time into an epoch-scoped
   set; or compute off-chain Tier-1 and anchor. **Recommendation:** record at vote time
   on-chain; and if that is not shipped by v0.3, **renormalize to 0.59/0.41 over the two
   measurable signals** rather than feed the term a fabricated constant — a weight with no
   input is worse than no weight.
3. **Who confirms a "network-wide outage"?** The freeze is a protective override with obvious
   abuse potential. Options: a deterministic in-consensus rule (freeze when the share of the
   active set below an uptime floor in the same epoch exceeds a param); a governance/multisig
   switch; an off-chain oracle. **Recommendation:** the deterministic rule — governance is too
   slow for a liveness event and an oracle adds a trusted third party to a consensus-critical
   path.
4. **Where WARP is computed.** ADR-0007 routes "heavy PS/reputation computation" to off-chain
   Tier-1, but WARP gates seats and money. **Recommendation:** the gating value is computed
   on-chain natively; only signals that cannot be derived in consensus are imported, anchored
   and ratified per Tier-1.
5. **WARP under non-ACTIVE status.** V-7 produces no PS for a non-ACTIVE validator, so WARP has
   no input during quarantine. Freeze, or decay? **Recommendation:** freeze — consistent with
   lazy EP decay (`epoch.go:98-110`); punishment belongs to the compliance/status layer and to
   ADR-0010, not to the smoother.
6. **Threshold 65 and initial 80** are asserted (above). Keep as baseline, mark
   governance-tunable within bounds, revisit at B2.

## Implementation (S10, November 2026)

The rule of §2 runs on-chain in `x/participation` from S10. Its open questions were ruled for
this release by a delegated decision (the design notes,
"decide, we can redo it later"); the rulings are recorded here as built.

- **R1 — PS input.** WARP reads the epoch's existing single-signal score,
  `PS_warp = computed_score × 100` (`computed_score` is uptime on 0–1). `types.WarpInput` is the
  only place the two scales meet; the snapshot keeps its 0–1 fields. Per open question 2's own
  reasoning — a weight with no input is worse than no weight — uptime carries the whole weight
  until BlockQuality and Governance have producers. *Cost:* WARP history before the multi-signal
  PS is uptime-only.
- **R2 — Outage freeze (Q3).** Not built. With an uptime-only PS a network-wide outage cannot
  lower anyone's PS: uptime is counted per block, and a halted chain produces no blocks. The
  freeze becomes necessary when a telemetry signal enters PS.
- **R3 — Missing-telemetry grace.** Not applicable: there is no telemetry signal.
- **R4 — Where computed (Q4).** On-chain, in `ComputeEpoch`, in the same pass and for the same
  validators as the snapshot. The snapshot carries the post-update value in a new field `warp`
  (field 9), so WARP history is readable per epoch without height-pinned reads. A snapshot
  written before S10 has no `warp`; queries render it as `null`, never as 0.
- **R5 — Non-ACTIVE (Q5).** No snapshot (V-7) means no update: WARP is frozen while a
  validator is not ACTIVE and moves again from the frozen value when it returns.
- **R6 — New validator.** The first scored epoch starts from `warp_initial` and applies that
  epoch's update, so a dead first epoch takes a newcomer from 80 to 28 at once.
- **R7 — Punishment.** `ZeroReputation` — the single punishment door of V-8 — sets WARP to 0
  and keeps the epoch WARP was last measured in. A validator punished before it was ever scored
  gets a zero row (`last_epoch` 0), so it does not later start from 80. The validator is then
  non-ACTIVE, so R5 keeps it at 0 until it returns. No closed snapshot is rewritten, its `warp`
  included. x/compliance names the in-flight epoch, `ceil(h / L)`: epoch e closes in
  x/participation's EndBlock at h = e·L, so a slash in that block still belongs to e, and from
  e·L+1 on it belongs to e+1. That snapshot does not exist yet when the sanction lands, and V-7
  gives the jailed validator none, so in practice the sanction changes WARP and nothing else.
  `ZeroReputation` still zeroes the named epoch's snapshot, its `warp` with its score, if one
  exists. *Fixed in review (2026-11-24):* x/compliance used `floor(h / L)` before, which is the
  last closed epoch at every height that is not a multiple of L, so the sanction rewrote a closed
  snapshot's score and uptime. That predates S10, which added the `warp` to what it rewrote; the
  fix ships with the v0.11.0 upgrade.
- **R8 — Params (§4).** Four new params, tunable through the existing `MsgUpdateParams`:
  `warp_fall` 0.65, `warp_rise` 0.10, `warp_initial` 80, `warp_threshold` 65. Validation is
  `0 < warp_rise < warp_fall ≤ 1` — the asymmetry is the decision, so a change that removes it
  is refused — and `0 ≤ warp_threshold ≤ warp_initial ≤ 100`, so a new validator starts
  eligible. The result is clamped to [0, 100] after every step; with valid params the rule cannot
  leave the range, and the clamp makes that a property of the code.
- **R9 — Upgrade.** WARP lives under a new prefix of the module's existing store, so no store
  key is added. `ConsensusVersion` goes 1 → 2; `Migrate1to2` writes the four params with their
  defaults and keeps `epoch_length_blocks` and `ep_decay`. No WARP rows are seeded: every
  validator meets R6 at its first post-upgrade epoch. The migration rides on the v0.11.0 upgrade
  handler's `RunMigrations`.

What else ships with it:

- **Store:** `WarpState { validator_address, value, last_epoch }` keyed by operator address
  bytes. Genesis exports and imports the rows (`warps`). Validation refuses an empty or
  undecodable address, a duplicate validator, a value outside [0, 100], and any row V-16 would
  report: one with `last_epoch` 0 must be exactly 0, and one with `last_epoch` > 0 must have a
  snapshot at that epoch in the genesis `scores`. A snapshot's `warp`, when set, must lie in
  [0, 100]. `InitGenesis` refuses params that do not validate, WARP's included, so a genesis
  written before S10 (no WARP params) cannot start with WARP silently off.
- **Row lifetime:** a row lives as long as the operator address does. Nothing deletes it, not
  even x/staking removing the validator, so a punished operator keeps its 0, and an operator
  that creates a validator again under the same address resumes from its old WARP, as EP already
  does. V-16 walks every row each epoch, so its cost and the genesis size grow with the number of
  validators ever scored or punished, not with the active set. Accepted for now; pruning on
  removal would hand a punished operator a fresh `warp_initial`.
- **Event:** `warp_updated` per stepped validator — `validator`, `epoch_id`, `ps`,
  `warp_before`, `warp_after`, `eligible` (WARP's own predicate, `warp ≥ threshold`).
- **Queries:** `GET /saicon/chain/participation/v1/warp/{validator_address}` and
  `GET /saicon/chain/participation/v1/warp` (paginated), each with the WARP params; CLI
  `saicond q participation warp|warps`.
- **Invariant V-16**, checked each epoch and logged, not halted: every row is stored under the
  validator it names, set and within [0, 100], and backed by a snapshot at its `last_epoch` —
  or, with `last_epoch` 0, exactly 0. (R7's zero row is why this is not "every validator with
  WARP has a snapshot".) Until WARP feeds consensus a breach distorts a preview, not a block.
- **WARP never gets in EP's way.** If the WARP params do not validate (`WarpParams.Validate`),
  or one validator's stored WARP is unreadable, WARP is left as it was and the error logged; the
  snapshot and EP are written as before. Params cannot get there through genesis or
  `MsgUpdateParams`, both of which validate them.
- **Consumer:** the voting-power preview in `x/rewards` (ADR-0008, *Implementation (S10)*).
  Nothing in consensus reads WARP yet: the CometBFT set and its powers are still x/staking's.

Still open after S10: open questions 1–3 (BlockQuality, the Governance signal, who confirms an
outage) and 6 (threshold and initial stay asserted until B2).

## Implementation (S11, December 2026)

PS v2 runs in `x/participation` from the v0.12.0 upgrade. It closes open questions 1–3 with
the rulings below, taken for this release by the S11 brief and its delegated decisions; each
records what it costs if it turns out wrong.

```text
PS = Σ wᵢ·sᵢ / Σ wᵢ   over the signals with input,   w = 0.50 / 0.35 / 0.15,   each sᵢ on 0–100
```

- **S1 — BlockQuality is proposer-turn success (Q1, option (a)).**
  `BlockQuality = min(100, 100 × proposed / (expected − 2.125))`. *proposed* is the number of
  the epoch's blocks whose header names the validator as proposer (`RecordProposer`,
  BeginBlock). *expected* is the validator's summed share of the voting power over the epoch's
  commits: each block adds `power / total` for every vote in the commit the block carries,
  absent votes included (`RecordEpochVotes`). CometBFT's proposer selection is a deterministic
  weighted round-robin, but over a window of blocks it does not hand a validator exactly its
  share: the priorities are kept within a spread of twice the total power, so in a stable set
  an always-up validator can propose up to 2 turns fewer than its share in a given epoch, and
  a newcomer starts at −1.125 × the total power, which costs it up to 2.125 turns in its first
  epoch. The 2.125 turns subtracted are that bound, exact for a stable set or a single join:
  there selection rounding never costs an honest validator anything. Measured on CometBFT's own
  `ValidatorSet` over 60 epochs of 100 blocks, set sizes 2–75 and power shares 0.5%–50%
  (`TestBlockQualityUnderCometBFTSelection`), an always-up validator fell short by at most 1.67
  turns and its block quality was 100 in every epoch; a newcomer scored 100 in its join epoch
  and the three after (`TestBlockQualityForANewcomerUnderCometBFTSelection`). The bound is not
  exact when the set changes inside the epoch: every change to the set or to a validator's
  power rescales and re-centres all priorities (`UpdateWithChangeSet`), so with other
  validators joining, leaving or changing power in the epoch, an always-up validator can fall
  a fraction of a turn beyond it. Observed in random change-set sweeps, not proven: at most
  **0.83 turns** beyond the bound (2.954 turns short, a validator that joined once, five change
  sets in the epoch); `TestBlockQualityUnderRandomSetChanges` holds it under a whole turn
  across several key sets and up to 15 change sets an epoch. The excess is small in turns, but
  the signal divides by `expected − 2.125`, so near the floor of expected turns it costs many
  points: the lowest block quality seen is **82.2**, a validator proposing 1 of 3.34 expected
  turns, 0.22 turns beyond the bound. Its PS is then about 93 (92.7 without governance input,
  93.8 with a full vote record), so its WARP steps a few points toward it (100 → 95.2) and
  stays far above the eligibility threshold of 65. A validator that **leaves the set and enters it
  again** within the epoch, or enters it twice, restarts at −1.125 × the total power each
  time and can fall a whole turn or more beyond (block quality 0 in the probe): it has **no
  block-quality input** for that epoch, renormalised like any missing signal. The module
  recognises it from the commits BeginBlock records: it keeps the height of the first commit
  of the epoch that included each validator (`epoch_first_commit`), and every block from there
  to the close carries a commit, so a validator in fewer commits than that was missing from
  one after its first. Its snapshot carries `reentered_set`. One that is down misses its turns,
  which another validator takes in a later round: proposing nothing is 0. Everything comes
  from ABCI data, so every node computes the same value. Below `block_quality_min_expected`
  expected turns (default **3**, bounds **[3, 10]**) the signal has **no input**: the floor
  stays above the 2.125 tolerated. *Cost if wrong:* a validator can miss up to two of its
  turns in an epoch at no cost to block quality. In the sweep, four or more missed turns
  were caught in every epoch, three in 71–100% of epochs depending on the share and the set,
  and two in only 0–67%. The commit is the previous block's set, so around a set change the
  expected turns lag the proposer set by a block or two; and a validator whose power share is
  below `3 / epoch_length_blocks` never has block-quality input (on the 100-block DevNet
  epoch: below 3% of the power). The re-entry rule drops block quality for the whole epoch of
  a validator that was out of the set for a single block; it reads the commits only, so a
  validator scored at the close but missing from its last commits (bonded again too late to
  appear in them) loses the input too; and in the epoch of the upgrade the observations from
  before it count, so a re-entry after the upgrade can go unseen in that one epoch. A block of
  the epoch whose commit is not recorded leaves every validator an observation short, so the
  whole set reads as re-entered and has no block-quality input for that epoch: the first block
  after a restart from an exported genesis (its last commit is empty at the initial height), a
  BeginBlock without CometInfo, or a swallowed `RecordEpochVotes` error. It is deterministic,
  and uptime and governance still carry the PS.
- **S2 — Governance is recorded at vote time (Q2).** The signal is the share, on 0–100, of the
  proposals whose voting period overlapped the epoch that the validator's operator account had
  voted on by the epoch's end. x/gov deletes votes at tally, so `x/participation` keeps its own
  record through x/gov's hooks: `AfterProposalVote` records a vote whose voter is a validator's
  operator account (`sdk.ValAddress(voter)` known to the registry); `AfterProposalDeposit` adds
  a proposal that enters its voting period. At each epoch close the proposals still in their
  voting period become the next epoch's set, and the votes on every other proposal are
  dropped. A vote **stands**: cast in one epoch, it counts in every later epoch the proposal
  overlaps, as long as x/gov holds it. At the close, a recorded vote on a proposal still in its
  voting period counts only if x/gov still holds that vote, and is dropped otherwise: the
  expedited tally deletes every vote and can leave the proposal in its voting period as a
  regular one, so a vote cast before it no longer counts, and a vote cast again is recorded
  again. A proposal tallied during the epoch keeps the votes recorded before the tally, since
  the tally is what deleted them. That holds for an expedited proposal converted to a regular
  one and tallied as regular in the same epoch too: a vote cast before the conversion, which
  the expedited tally deleted, still counts at the close, since the proposal is no longer in
  its voting period. A proposal that x/gov no longer holds at the close
  (cancelled) leaves the denominator. No overlapping proposal is **no input**. The hooks never
  fail a governance message: what cannot be recorded is logged. *Cost if wrong:* a validator that votes late is
  scored 0 for that proposal in the epochs before its vote; a vote cast by a delegator, or by
  an account other than the operator's own, does not count (a grantee voting for the operator
  through `authz` does, since the voter is then the operator).
- **S3 — Renormalisation.** A signal with no input is dropped and the remaining weights are
  renormalised to sum to 1; it is never replaced by a constant (Q2's own reasoning). Uptime and
  block quality alone weigh 0.588/0.412, uptime and governance 0.769/0.231, uptime alone 1.
  The PS is computed in one division and clamped to [0, 100]; the reported weights are
  `wᵢ / Σ wᵢ` rounded to 18 decimals each.
- **S4 — The outage freeze is a deterministic in-consensus rule (Q3).** Among the validators
  scored this epoch that have enough uptime observations (S5), if the share of their
  **consensus power** held by those whose uptime is below `outage_uptime_floor` (default
  **0.50**, bounds **[0.10, 0.90]**) **exceeds** `outage_share_threshold` (default **1/3**,
  bounds **[0.20, 0.50]**), the epoch is an outage: `participation_outage` is emitted (power
  below, power counted, share, the two validator counts, floor, threshold), every snapshot of
  the epoch carries `outage = true`, a `warp_held` event names each validator, and **no scored
  validator's WARP moves, in either direction**. PS, snapshots and EP are written as in any
  epoch. The recovery of a validator outside the consensus set (below) reads no measurement
  and is not held. A
  validator's power is its expected turns: its summed share of the commit power over the
  epoch's blocks, so a validator that was in the commits for part of the epoch weighs that
  part. The share and the default threshold are 18-decimal quotients, and each block's share
  is rounded to 18 decimals before it is summed, so when the power below the floor is exactly
  a third, rounding at the 18th decimal decides: an equal split ties and is not an outage,
  while some splits round just above a third and are one (six validators of 1/18 each below
  beside one of 12/18 up: share 0.333333333333333335; `TestOutageAtExactlyAThird`). An exact
  comparison would need integer power sums kept per validator for every block; the rounding
  is deterministic on every node. Uptime exactly at the floor is not below it. A third of the power
  is what CometBFT can lose and still commit: past it, the chain itself is at risk, which is
  what "network-wide" means here. The bounds keep governance from switching the rule off
  (threshold 1, floor 0) or making it fire every epoch. *Cost if wrong:* every committed block
  carries more than two thirds of the power, so the validators below the floor can hold more
  than a third of it only through outages staggered across the epoch; a correlated outage of
  less than a third of the power never freezes WARP, and one of more halts the chain and
  leaves no commits to measure. The rule is therefore narrow: it covers rolling outages, not a
  single simultaneous one. In an outage epoch every PS is still recorded and EP follows it as
  in any epoch.
- **S5 — Missing telemetry and its grace.** In consensus, a validator's telemetry is its
  presence in the commits. A validator scored at the close with fewer uptime observations
  (commits of the epoch it appears in, signed or absent) than a tenth of the most any scored
  validator had, and at least one (`types.MinUptimeObservations`), has missing telemetry:
  usually it appears in none, and one that entered the set in the epoch's last blocks has a
  vote or two, too few to tell being down from arriving late. The **first** epoch of such a run
  is no evidence: no PS (`computed_score` 0), WARP held (`warp_held`, reason
  `telemetry_grace`), nothing earned, and the epoch itself neither decayed nor charged later
  as an idle one; the idle epochs before it are decayed, as a scored epoch would decay them, so
  a graced return does not erase a gap. The **next** consecutive one scores **0** on telemetry
  alone (uptime signal 0 at weight 1) if the validator signed none of the epoch's blocks: WARP
  falls and EP decays as for any zero. One in which it signed any of the few blocks it was in
  is graced again: its observations are too few to score and are not silence. A single
  signature qualifies, and EP and WARP are held across repeated graced epochs: nothing is
  earned, the graced epochs are not decayed, and WARP does not move. A run is
  consecutive snapshots with
  `telemetry_missing`; an epoch in which the validator is not scored (not ACTIVE) ends it. The
  previous snapshot continues the run only if its epoch was the validator's last close (its EP
  `last_epoch_update`): epoch ids are `height / epoch_length_blocks`, so a longer epoch reuses
  ids and the snapshot under the previous id can be an old one. A validator with enough
  observations that signed none of them scores **0** the same way, on uptime alone: block quality and
  governance are dropped for that epoch, so a vote no longer keeps an offline validator's PS
  above 0 and its EP growing.
  Until S11 no observation read as uptime 1 ("benefit of the doubt"); that is gone.
  *Cost if wrong:* the routing and the stake queue read `computed_score`, so a grace epoch
  takes the validator out of routing for that epoch. A validator bonded in x/staking but outside
  the CometBFT set is not read as missing telemetry: from v0.12.0 x/participation skips it at the
  close like a non-ACTIVE one (x/selection's `InConsensusSet`), so it has no snapshot, and an epoch
  with no snapshot ends a run of missing telemetry. The bar for evidence is relative: on the 100-block
  DevNet epoch it is 10 commits, on a 14,400-block epoch 1,440 (2.4 hours at 6-second
  blocks), and an epoch shorter than 20 blocks has a bar of 1. A validator in the set for less
  than a tenth of the epoch is graced whatever it did there, and scores 0 only in a second
  consecutive short epoch in which it signed nothing; one that signs at least once in every
  short epoch is graced every time, its EP and WARP held and its `computed_score` 0, which
  keeps it out of routing.
  If the whole set rotated within the epoch, the most-observed validator has fewer
  observations and the bar is lower. The bar is taken over the validators scored at the
  close, since V-16b recomputes it from the epoch's snapshots and the counters are cleared at
  the close; taking it over every validator with observations would need the bar kept in
  state. So when the validators that were in the set all epoch are not scored at the close
  (not ACTIVE), the bar falls with them, and a late entrant can be scored on a vote or two
  (PS 0 if it signed none of them).
- **S6 — Scales.** The PS is computed on 0–100 and WARP reads it unchanged. The scales now meet
  in `types.ComputedScore`, `computed_score = PS / 100`, derived from the PS and never the other
  way round (`types.WarpInput` is off the path). It keeps the 0–1 scale that EP, the delegation
  router (`min_route_score`) and the stake queue read; those now read the multi-signal score.
- **S7 — The snapshot carries the breakdown** in new fields 10–25, so older readers are
  unaffected: `ps_version` (2; 0 on older snapshots), the three signals (absent when no
  input), the three weights used, `ps`, `outage`, `telemetry_missing`, `telemetry_grace`, the
  counts behind the signals (`blocks_proposed`, `proposer_turns_expected`, `gov_proposals`,
  `gov_proposals_voted`), and `reentered_set` (S1). The existing snapshot query returns them; in its REST JSON a signal
  with no input is `null` and a signal of 0 is `"0.000000000000000000"`. The CLI prints the
  flags and counts always and omits a signal with no input.
- **S8 — Params.** Three new governed params, each with hard bounds, tunable through the
  existing `MsgUpdateParams`, which refuses values outside them, as genesis does. If stored
  params fail the bounds anyway, the epoch runs without the outage rule and without block
  quality, and logs it; uptime, governance, EP and WARP go on.
- **S9 — Upgrade.** `ConsensusVersion` 2 → 3; `Migrate2to3` writes the three defaults and keeps
  everything stored. The new state lives under new prefixes of the module's store, so no store
  key is added. The v0.12.0 handler also runs `upgradeV0120PS`, which writes the DevNet values
  (the defaults) and seeds the governance record from x/gov: the proposals in their voting
  period and the votes validator operators already cast on them (x/gov keeps votes until
  tally). A proposal that closed earlier in the epoch in progress is not recoverable and is not
  counted. The first snapshot after the upgrade has `ps_version` 2; earlier ones keep 0.
- **Recovery outside the consensus set (2026-12-07).** A bonded, ACTIVE validator outside the
  consensus set is not scored (S11 selection design, R4). As first built, its WARP therefore
  stayed where it was, and x/selection leaves a validator whose WARP is below
  `warp_threshold` out of its pool (ADR-0008, *Implementation (S11)*): once unseated for a low
  WARP, nothing moved the value again, and in selected mode the validator never returned. The
  design had refused to score unseated validators precisely so that none would be shut out for
  good, and had missed that a WARP frozen below the line does the same. Now, at each epoch
  close and after the scored validators, `recoverWarp` (`x/participation/keeper/warp.go`) reads
  the row of each bonded, ACTIVE validator outside the set: no row (it reads as
  `warp_initial`, at or above the threshold) and a `last_epoch` 0 row (R7's punishment of a
  validator never scored) are left alone; a value at or above `warp_threshold` stays frozen, as
  before; a value below it takes one step toward the start value:

  ```text
  WARP ← min(warp_initial, WARP + max(warp_rise × (warp_initial − WARP), 1))
  ```

  At the defaults (80 / 65 / 0.10) a validator at 55 reads 57.5, 59.75, 61.775, 63.5975 and
  65.23775 after five closes, and is frozen there. The step never lowers a value and never
  passes `warp_initial`.
  - **The 1-point minimum** is the constant `types.WarpRecoveryMinStep`. The params allow
    `warp_threshold == warp_initial` (R8); there `warp_rise × (warp_initial − WARP)` shrinks
    with the gap and would leave WARP just under the threshold at decimal precision, which is
    the same lock-out. With the minimum a validator below the threshold reaches it within
    `ceil(warp_initial − WARP)` closes (from 79.5 with both at 80, in one). At the default
    `warp_rise` it binds only above 70, so below the default threshold the step is
    `warp_rise` alone and the path above is unchanged by it.
  - **`last_epoch` is kept.** A recovery is not a measurement, as R7's zero is not, so the row
    stays backed by the snapshot of the epoch that last measured it and V-16 holds unchanged.
    The row's value can now differ from that snapshot's `warp`, as it already could after a
    zero. The step writes no snapshot, no EP, no reward and no `warp_updated`.
  - **Event:** `warp_recovered` per step, with `validator`, `epoch_id`, `warp_before`,
    `warp_after` and `eligible`: the `warp_updated` keys, without `ps`.
  - **Only below the threshold.** The reason not to score an unseated validator holds
    unchanged: it signs nothing, so its "no votes" would read as full uptime (WARP drifts to
    100) or as missing telemetry (WARP falls to 0, and it could never re-enter the pool). At
    or above the threshold its WARP already keeps it in the pool, so freezing it costs it
    nothing and keeps the value it earned. Below it, the recovery is a move toward the start
    value, not a score: it can reach `warp_initial` and no higher.
  - **No measurement, so no freeze.** S4's outage freeze holds the WARP of scored validators,
    whose PS an outage distorts; a recovery reads no PS and runs in an outage epoch as in any
    other.
  - **Never in the close's way.** With WARP params that do not validate, the close already
    logs them and moves no WARP; it takes no recovery step either. A row that cannot be read
    or holds a value outside [0, 100], or a write that fails, is logged and the WARP left as
    it was; the close goes on. The recovery is a step of the close and shares its fate: a
    close that returns an error before it, while collecting its inputs or at the first
    validator whose scoring fails, takes no recovery step. The module logs the error and the
    chain goes on (`x/participation/module/module.go:212-216`); the same failure already
    leaves the validator it stopped at without its EP and WARP step (its snapshot may already
    be written, and the block's V-7, V-16 and V-16b checks do not run), and every one after
    it in the walk unscored with its WARP unmoved; while it persists no unseated validator
    recovers either.
  - **Who it reaches.** Every bonded, ACTIVE validator outside the set whose row is below the
    threshold with a `last_epoch` above 0. Each either stays out for its own reason or
    returns normally:
    - unseated for a low WARP: returns as above;
    - lost the draw, its WARP having fallen between the snapshot and the rotation: competes
      again at the next snapshot once it crosses;
    - a stock-mode validator waiting to enter (`pending`): WARP does not decide the stock
      set, and it enters through the stock steps as before;
    - a pending or deferred exit: stays out of the pool for its exit (`exit filed`), and its
      WARP freezes once the exit takes effect and x/staking unbonds it (ADR-0017);
    - a seat cut for the entity seat or stake cap, or for the seat count: stays out while
      that cause holds and returns normally when it clears;
    - a frozen seat: stays ACTIVE and in the pool under its former entity, with no lottery
      ticket, and returns by rank as before;
    - back from an x/slashing unjail: while jailed it is unbonding and not ACTIVE, so its
      WARP is frozen; once bonded and ACTIVE again it returns normally.

    A validator that is not ACTIVE stays frozen (R5, below). The `last_epoch` 0 guard skips
    rows punished before any score, and it must: genesis validation and V-16 require such a
    row to be exactly 0. It is not what keeps a punished validator out; its tombstone and
    its registry status do. `ZeroReputation` runs from x/compliance's slashing hook on any
    positive slash fraction (`x/compliance/keeper/hooks.go:68-100`) and from the
    coordinated-attack sanction, whose target must already be tombstoned
    (`x/compliance/keeper/sanction.go:167-168`, `:336`); at the policy values only
    a double-sign has one (`slash_fraction_downtime` is 0), the double-signer is tombstoned,
    and the governed unjail refuses a tombstoned validator
    (`x/compliance/keeper/msg_unjail.go`), so it never becomes ACTIVE again. If governance
    set a positive downtime fraction, a validator zeroed after its first score would, once
    unjailed and unseated, recover from 0 in 16 closes, and one zeroed before its first
    score would keep its 0 row and stay out of the pool in selected mode (DEVELOPMENT.md
    §1.4, planned for S12).
  - *Cost if wrong:* a validator that is still broken comes back just the same: from 55 it
    crosses the threshold five closes after it left, is in the next round's pool and can be
    seated at that rotation, and then holds the seat until the rotation after, as any
    validator whose WARP falls while seated does. Seated, it is scored on its work again: one
    epoch at PS 0 takes 65% of its WARP, so the next rotation snapshot leaves it out again. A
    node that stays degraded therefore cycles, and at the defaults its seated share depends
    on its steady PS while seated (computed by script over 336 epochs):

    | Steady PS while seated | Seated share | Seated epochs |
    |---|---|---|
    | about 54.6 up to 65 | 50% | 7 of every 14 |
    | about 26.9 up to 54.6 | 33% | 7 of every 21 |
    | below about 26.9 | 25% | 7 of every 28 |

    Before this rule the share was 0: once out, never back. A PS below 26.9 needs uptime
    under about 54% (0.50 × uptime ≤ PS), and x/slashing's downtime rule jails a validator
    that signs less than half of a 100-block window, so most validators in the last row are
    jailed first. Each return is an entrant and enters under the change cap: the validators
    that have not signed since they entered hold at most `max_power_change` of the power
    together (ADR-0008, *Implementation (S11)*, "Liveness"). A validator that would score
    below 80 gains WARP faster unseated, 0.10 × (80 − WARP) per close, than working, 0.10 ×
    (PS − WARP); but one step from below 65 lands at most at 66.5, it earns no PoP reward and
    no fees while out, and it cannot choose to be unseated without leaving ACTIVE or the
    bonded set, which freezes its WARP. The recovery never raises a WARP above
    `warp_initial`.
- **Unchanged.** WARP stays frozen while a validator is not ACTIVE (R5), and the reward split
  is untouched: PS gates EP (V-2 needs EP > 0) and feeds WARP, and the split among eligible
  validators stays equal.

What else ships with it:

- **Invariant V-16b**, checked each epoch and logged, never halted, like V-16: every snapshot
  of the closed epoch has `ps_version` 2; signals, PS and weights are in range; a weight is
  positive exactly when its signal has input and the weights sum to 1; the PS is its weighted
  signals; `computed_score` is PS / 100, or 0 without a PS; a PS exists exactly when the epoch
  is not a grace epoch; telemetry is missing exactly when the snapshot has fewer observations
  than a tenth of the most on any snapshot of the epoch (at least one), and missing telemetry
  is scored rather than graced only when no block was signed; a validator with enough
  observations and no block signed has PS 0 and no block-quality or governance input; one that
  re-entered the set has no block-quality input; the uptime, block-quality and governance
  signals recompute from the counts on the snapshot; the outage flag is the same on every snapshot of
  the epoch; a held WARP did not move in the epoch and a stepped one reached the stored row.
  After `epoch_length_blocks` grows, a reused epoch id can still hold snapshots of validators
  not scored again; V-16b reads them too, so the bar it recomputes can differ from the close's
  and log a false `telemetry_missing` breach, and a stale snapshot whose `outage` flag differs
  from the new close's logs a false outage-flag breach, as does a stale snapshot of a
  validator unseated since whose WARP has recovered under the same `last_epoch` (V-16b only
  logs). V-7 halts on such a
  snapshot when its validator is no longer ACTIVE, so until S12 governance must not raise
  `epoch_length_blocks`; lowering it does not reuse ids (DEVELOPMENT.md §1.4; planned: epoch ids
  continue across a length change and a zero-height export — S12).
- **Events:** `participation_score_computed` gains `ps`, `uptime_signal`,
  `block_quality_signal`, `governance_signal`, `outage`, `telemetry_grace`; new
  `participation_outage` and `warp_held` (`reason` `outage` or `telemetry_grace`, `warp`).
- **Genesis:** the block-quality counts and the governance record of the epoch in progress are
  exported and imported (`epoch_blocks_proposed`, `epoch_proposer_turns`,
  `epoch_first_commit`, `epoch_gov_proposals`, `gov_votes`), with validation of addresses,
  duplicates, turns and heights.
- **Cost:** BeginBlock now writes one expected-turns entry per validator in the commit and one
  proposed count per block, besides the signed/missed counters, and reads the first-commit
  height of each, written once per validator per epoch; this feeds 🔒 **B1** with the
  rest of the epoch work.

Still open after S11: open question 6 (threshold and initial stay asserted until B2), and the
recalibration of every value here over real epochs (B2).

## Consequences

### The gap between this ADR and the running code

*2026-11-24:* the bullets below describe the tree before S10. Those on WARP's absence, the
snapshot's missing field and the params without WARP are superseded by
[Implementation (S10)](#implementation-s10-november-2026); single-signal PS, the scale split
(now pinned in `types.WarpInput`) and EP decay still hold.
*2026-12-03:* single-signal PS, the scale split, the snapshot without per-signal values and
the params without the outage rule are superseded by
[Implementation (S11)](#implementation-s11-december-2026); EP decay still holds.

- **PS is single-signal today.** `uptimeWeight = 1.0` (`epoch.go:18`) and
  `score := uptimeWeight.Mul(uptime)` (`epoch.go:118`). Two of the three Register signals have
  no producer at all. The weighted-sum structure and the snapshot proto were left open for
  exactly this (`epoch.go:56-59`), so this is an extension, not a rewrite.
- **Scale mismatch.** `computed_score` and `uptime_fraction` are `LegacyDec` on **0–1**
  (`chain/proto/chain/participation/v1/types.proto:19-28`); the Register's PS and the WARP
  threshold 65 are on **0–100**. Either the snapshot changes scale (state-breaking) or the
  conversion is pinned in one place; the choice must be explicit, not incidental.
- **WARP does not exist anywhere in the chain.** No type, no store, no param, no query — the
  only occurrences in the repo are historical mission notes
  (the engineering organisation's records, "WARP deferred").
  Everything that reads WARP today (VP, the selection pool, the Register's double-sign rule)
  is therefore also unbuilt.
- **The snapshot proto has no room for WARP or per-signal values.** `ParticipationScoreSnapshot`
  carries `blocks_signed/missed`, `votes_participated`, `uptime_fraction`, `computed_score`
  (`types.proto:13-33`). Recording per-signal contributions plus the post-update WARP requires
  new fields (append-only) and a genesis/export path for the WARP store.
- **Params carry no weights.** `DefaultParams()` is `(epoch_length_blocks=100, ep_decay=0)`
  (`chain/x/participation/types/params.go:19`). The DAO cannot tune what does not exist; §2.10
  is aspirational until Params grow.
- **The EP decay engine ships but is off.** `ep_decay = 0` by default (`params.go:19`), and
  `decayEP` no-ops on zero (`epoch.go:28-39`). WARP and EP decay are two different
  time-discounting mechanisms; if both are ever enabled, the combined incentive has never been
  simulated — Stage 1 swept WARP only.

### Interaction with V-7 and V-8

- **V-7 propagates to WARP for free.** PS snapshots exist only for ACTIVE validators — enforced
  by construction (`epoch.go:98-110`) and by a fail-loud EndBlock panic
  (`chain/x/participation/keeper/invariants.go:27`, `chain/x/participation/module/module.go:198-201`).
  A WARP update driven by PS inherits that gate: a quarantined validator simply stops receiving
  updates. This is the freeze recommended in open question 5, and it means a validator can
  emerge from quarantine with its pre-quarantine WARP intact — deliberate, but it must be
  stated, because it is the case ADR-0010 will want to override.
- **V-8 blocks the Register's double-sign rule.** V-8 says punishment never mutates EP
  (DEVELOPMENT.md §1.3 line 55); the Register requires **WARP/PS → 0 on double-sign**
  (§2.6 line 162). Those are incompatible as stated for PS, and WARP is not covered by V-8 at
  all. **ADR-0010 owns that revision**; this ADR deliberately does not perform it and does not
  write a punishment path into `x/participation`.
- **V-8 is weaker in code than the docs claim.** §1.3 describes the invariants as "EndBlock
  assertions that panic", but there is no `V-8` runtime assertion: the five invariant functions
  in the tree are V-1, V-2, V-3, V-5, V-7
  (`chain/x/validatorregistry/keeper/invariants.go:25`, `:74`, `:188`,
  `chain/x/rewards/keeper/invariants.go:28`, `chain/x/participation/keeper/invariants.go:27`).
  V-8 holds by **single-writer construction** — `SetEP` has exactly one non-test caller,
  `ComputeEpoch` (`chain/x/participation/keeper/scores.go:34` ← `epoch.go:163`) — plus one unit
  test (`chain/x/participation/keeper/ep_v8_test.go:21`). Implementation debt to record, and a
  constraint on ADR-0010: revising V-8 means revising a convention and a test, not a runtime
  check.

### Operational consequences of the asymmetry

- **A single half-bad epoch can deactivate a validator.** From WARP = 90, one epoch at PS = 50
  gives `90 − 0.65·40 = 64` — below the eligibility threshold immediately — and **13** epochs
  of perfect participation to return to 90. Operators must understand
  that the eligibility line is roughly "one bad day away" at any WARP below ~100.
- **The filter is downward-biased under noise.** With PS = 100 and one dead epoch every 30
  (mean PS 96.7), long-run mean WARP is **78.9** with troughs at **33.9** — i.e. a validator
  with 96.7% mean quality spends part of every month ineligible. This is intended pressure, but
  it is also the mechanism most likely to be misread as a bug by honest operators.
- **New validators are exposed.** Starting at 80, a single dead first epoch drops WARP to
  **28** and costs **7** clean epochs before first eligibility. Today's "benefit of the doubt"
  default (`signing.go:92-95`: `total == 0 ⇒ uptime = 1`) covers a validator that is not yet in
  the set, but not one that is in the set and misses everything. *2026-12-03:* that default is
  gone; an epoch with no observation is graced once and then scores 0 (S5).
- **Outage exposure is asymmetric by design.** A 3-day outage costs ~10 epochs of ineligibility
  (≈10 days at a 24h epoch) — acceptable for a chain that pays for participation, expensive for
  a validator with a hardware failure. The telemetry-freeze rule is what keeps this from firing
  on *network-wide* events; it does nothing for single-operator outages, which is the point.
  *2026-12-03:* the outage rule built in S11 (S4) counts consensus power, so "single-operator"
  now means any group below a third of the power: an operator with several validators is one
  group, and its WARP falls unless what it took down, over the epoch's commits, exceeds a
  third of the power.

### Cost and scope

- `ComputeEpoch` already iterates the full validator set in one block
  (DEVELOPMENT.md §2.1 line 93). Adding two signals plus a WARP read/write per validator makes
  the epoch-boundary block heavier — this feeds 🔒 **B1** (consensus benchmark for set 60) and
  must be measured before the production epoch length is chosen.
- Adding WARP to the reward path is **not** in this ADR. Today's gate is three predicates —
  ACTIVE, C = 1, EP > 0 (`chain/x/rewards/keeper/emission.go:108-134`). Rewards become ∝ VP
  (and therefore ∝ WARP) only via ADR-0008/ADR-0011.

## Alternatives considered

- **Keep uptime-only PS (status quo).** Cheapest; rejected on measured grounds — 43.8% false
  acceptance of selective participants (§3.2 line 270). It also leaves "participation pays"
  meaning "signing pays".
- **Symmetric EMA (v1, α ≈ 0.3).** Simpler, one parameter, no fairness argument about
  asymmetry; rejected because equal recovery speed removes the deterrent — a validator can
  alternate cheating and repairing at no net cost.
- **Symmetric-fast 0.8/0.2.** The Stage 1 comparator: faster recovery (5 epochs by our
  recomputation vs 10), but 43.8%/2.67% false acceptance and WARP volatility 0.359 vs 0.189.
  Rejected: the false-acceptance rate is the thing the score exists to prevent.
- **Hard threshold with no smoothing** (evict whenever PS < 65 in any epoch). Maximum
  responsiveness, no state to carry; rejected — a single network hiccup would evict honest
  validators, and the metric would be pure noise at epoch granularity.
- **Retain the v1 four-signal split.** Rejected with the rest of the v1 economic model
  (§2.11); the fourth signal had no defined producer either, and three signals with two
  measurable is already one too many (open question 2).
- **Start new validators at WARP = 65 (at the line) or 100 (clean slate).** 65 makes the first
  epoch decisive and punishes cold starts; 100 hands newcomers maximum voting power before any
  evidence exists. 80 is the Register's compromise — asserted, not swept, and recorded here as
  such.

## References

- [DEVELOPMENT.md](../DEVELOPMENT.md) — §2.0 (lines 79–87), **§2.2** (95–106), §2.6 (162),
  §2.10 (197–199), §2.11 (205–206), **§3.1** (234–241), **§3.2 Stage 1** (270), §3.3 (289–291),
  **§3.4 honesty** (300–316), §4 Q4 (333–340), §5 **B2** (368).
- Code: `chain/x/participation/keeper/epoch.go`, `signing.go`, `invariants.go`, `scores.go`,
  `chain/x/participation/module/module.go`, `chain/x/participation/types/params.go`,
  `chain/proto/chain/participation/v1/{params,types}.proto`,
  `chain/x/rewards/keeper/emission.go`, `chain/x/compliance/keeper/hooks.go`.
- [ADR-0007](ADR-0007-onchain-offchain-contract-cost-split.md) — on-chain / off-chain Tier-1
  placement rule for scoring computation.
- ADR-0008 (VP + selection, consumes WARP), ADR-0010 (slashing + **V-8 revision**),
  ADR-0011 (emission), ADR-0013 (bounded DAO authority) — to be written.
