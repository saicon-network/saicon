#!/usr/bin/env bash
# Rehearse the v0.12.0 in-place upgrade (S11: open validator positions and the exiting
# operator's own stake back 50 days after its exit, ADR-0017; the commission bounds, ADR-0013;
# Participation Score v2, ADR-0009; x/selection, ADR-0008), locally and without Docker, on a
# DevNet-shaped chain of one validator: a node on the OLD binary is taken through a
# software-upgrade proposal, halts at the upgrade height, and is restarted on the NEW binary on
# the very same home.
#
#   bash ./scripts/rehearse-upgrade-v0.12.0.sh                 # old = tag v0.11.1
#   OLD_REF=<commit> bash ./scripts/rehearse-upgrade-v0.12.0.sh
#   KEEP=1 bash ./scripts/rehearse-upgrade-v0.12.0.sh          # keep the temp dir (home, logs, binaries)
#
# Checked: before the upgrade the genesis validator holds the 60-day lock-up; after it, its
# registry record is byte-for-byte the same JSON, the handler logged its four steps in order
# (commission, PS v2, selection, the running lock), the registry is at consensus version 2, and
# an exit request is refused with the unlock time. The commission floor (x/staking's
# min_commission_rate) is 5% and the ceiling 20%; x/participation is at consensus version 3 with
# the PS v2 params; x/selection is at version 1 with its default params but min_seats 1, in
# stock mode, and its mirror (the active-set query at height h) equals the set CometBFT holds
# at h + 2.
# Then a second validator created after the upgrade (small power, no node of its own, so the
# one node keeps consensus) has no lock-up, asks to exit, is listed as pending, and in the
# first block after the next epoch boundary (T0) has its own stake undelegated and leaves the
# set, with T0 recorded, and with it the held unbonding entry created at T0 and the return time
# T0 + 50 days (listed by held-exits; x/staking's entry is on hold): a reward decision exists
# for the epoch that closed at the boundary and none for the epoch after. The 50 days
# themselves are not waited out here; app/exit_stake_test.go moves block time through them.
# The second validator signs no block, so its
# closing-epoch decision is recorded as ineligible; that a validator which did sign is paid for
# that epoch is proven by app/exit_test.go.
# Then the genesis validator (its own entity, with a VRF key bound in genesis, as on the DevNet)
# submits its VRF output for the next round; the round is drawn, x/selection's rotation seats it
# by ranking at its VP power, the mirror equals CometBFT's set again, and the chain goes on for
# two more epochs, scored by PS v2. No block from the upgrade on carries selection_step_failed.
#
# The old binary is built from OLD_REF in a temporary git worktree (removed at exit), the new
# one from the current tree. Both run natively on 127.0.0.1 ports 36656/36657/39090.
set -euo pipefail
source "$(dirname "$0")/lib-narrate.sh"

OLD_REF="${OLD_REF:-v0.11.1}"
CHAIN_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_DIR="$(git -C "$CHAIN_DIR" rev-parse --show-toplevel)"
CHAIN_ID=saicon-rehearse-1
UPGRADE=v0.12.0
RPC_PORT=36657
NODE="tcp://127.0.0.1:${RPC_PORT}"
SCN=100000000
EPOCH=10

TMP="$(mktemp -d "${TMPDIR:-/tmp}/saicon-rehearse-v012.XXXXXX")"
HOME_DIR="$TMP/home"
OLD_BIN="$TMP/old/saicond"
NEW_BIN="$TMP/new/saicond"
WORKTREE="$TMP/old-src"
NODE_PID=""

stop_node() {
  [ -n "$NODE_PID" ] || return 0
  kill "$NODE_PID" 2>/dev/null || true
  for _ in $(seq 1 20); do kill -0 "$NODE_PID" 2>/dev/null || break; sleep 1; done
  kill -9 "$NODE_PID" 2>/dev/null || true
  NODE_PID=""
}
cleanup() {
  local rc=$?
  stop_node
  if [ "$rc" != 0 ]; then
    for f in old.log new.log; do
      [ -f "$TMP/$f" ] && { printf '\n--- tail of %s ---\n' "$f" >&2; tail -n 25 "$TMP/$f" | cut -c1-300 >&2; }
    done
  fi
  git -C "$REPO_DIR" worktree remove --force "$WORKTREE" >/dev/null 2>&1 || true
  git -C "$REPO_DIR" worktree prune >/dev/null 2>&1 || true
  if [ "${KEEP:-0}" = 1 ]; then echo "kept: $TMP" >&2; else rm -rf "$TMP"; fi
}
trap cleanup EXIT

# --- helpers ------------------------------------------------------------------
KR=(--keyring-backend test --home "$HOME_DIR")
TXF=(--chain-id "$CHAIN_ID" --node "$NODE" --fees 0nscn --gas 600000 -y -o json)

height() { curl -s "http://127.0.0.1:${RPC_PORT}/status" | jq -r '.result.sync_info.latest_block_height' 2>/dev/null || echo 0; }
wait_height() { # target [max seconds, default 180]
  local h=0
  for _ in $(seq 1 "${2:-180}"); do
    h=$(height); [ "${h:-0}" -ge "$1" ] 2>/dev/null && return 0; sleep 1
  done
  fail "node did not reach height $1 (last seen: ${h:-none})"
}
tx_result() { # hash -> the tx's JSON once it is in a block, or {}
  local r=""
  for _ in $(seq 1 30); do
    r=$("$1" q tx "$2" --node "$NODE" --home "$HOME_DIR" -o json 2>/dev/null || true)
    [ -n "$r" ] && break; sleep 1
  done
  echo "${r:-{\}}"
}
tx() { # bin args... ; waits for the tx to be in a block and checks its code
  local bin=$1; shift
  local out r
  # stderr kept apart: the binary may print warnings there, and stdout must stay JSON.
  out=$("$bin" tx "$@" "${KR[@]}" "${TXF[@]}" 2>"$TMP/tx.err") || fail "tx broadcast failed: $out $(cat "$TMP/tx.err")"
  [ "$(jq -r '.code // 1' <<<"$out")" = 0 ] || fail "tx refused at CheckTx: $(jq -r '.raw_log // .' <<<"$out")"
  r=$(tx_result "$bin" "$(jq -r .txhash <<<"$out")")
  [ "$(jq -r '.code // 99' <<<"$r")" = 0 ] || fail "tx failed in the block: $(jq -r '.raw_log // "not in a block"' <<<"$r")"
  TX_HEIGHT=$(jq -r .height <<<"$r")
}
tx_refused() { # bin args... ; the tx must be refused, at CheckTx or in the block; sets REFUSAL
  local bin=$1; shift
  local out r
  if ! out=$("$bin" tx "$@" "${KR[@]}" "${TXF[@]}" 2>"$TMP/tx.err"); then REFUSAL="$out $(cat "$TMP/tx.err")"; return 0; fi
  if [ "$(jq -r '.code // 1' <<<"$out" 2>/dev/null)" != 0 ]; then REFUSAL=$(jq -r '.raw_log // .' <<<"$out"); return 0; fi
  r=$(tx_result "$bin" "$(jq -r .txhash <<<"$out")")
  [ "$(jq -r '.code // 99' <<<"$r")" != 0 ] || fail "the tx was accepted: $(jq -c . <<<"$r" | cut -c1-300)"
  REFUSAL=$(jq -r '.raw_log // "not in a block"' <<<"$r")
}
start_node() { # bin logfile
  "$1" start --home "$HOME_DIR" --minimum-gas-prices 0nscn --api.enable=false >"$2" 2>&1 &
  NODE_PID=$!
}
eq() { [ "$1" = "$2" ] && ok "$3: $1" || fail "$3: got '$1', want '$2'"; }

# --- 1. the two binaries ------------------------------------------------------
step "Build the old binary ($OLD_REF) and the new one (this tree)"
git -C "$REPO_DIR" rev-parse --verify --quiet "${OLD_REF}^{commit}" >/dev/null || fail "OLD_REF '$OLD_REF' is not a commit/tag of this repository"
git -C "$REPO_DIR" worktree add --detach "$WORKTREE" "$OLD_REF" >/dev/null 2>&1 || fail "git worktree add $OLD_REF failed"
mkdir -p "$TMP/old" "$TMP/new"
(cd "$WORKTREE/chain" && go build -o "$OLD_BIN" ./cmd/saicond) || fail "building $OLD_REF failed"
(cd "$CHAIN_DIR" && go build -o "$NEW_BIN" ./cmd/saicond) || fail "building the current tree failed"
ok "old: $OLD_REF ($(git -C "$REPO_DIR" rev-parse --short "$OLD_REF^{commit}"))   new: current tree ($(git -C "$REPO_DIR" rev-parse --short HEAD))"

# --- 2. a single-node chain on the old binary ---------------------------------
step "A single-node chain on the old binary"
"$OLD_BIN" init rehearse --chain-id "$CHAIN_ID" --default-denom nscn --home "$HOME_DIR" >/dev/null 2>&1
"$OLD_BIN" keys add validator "${KR[@]}" --no-backup >/dev/null 2>&1
"$OLD_BIN" keys add attestor "${KR[@]}" --no-backup >/dev/null 2>&1
"$OLD_BIN" keys add second "${KR[@]}" --no-backup >/dev/null 2>&1
"$OLD_BIN" genesis add-genesis-account validator "1000000000000000nscn" "${KR[@]}"
"$OLD_BIN" genesis add-genesis-account attestor "10000000000nscn" "${KR[@]}"
"$OLD_BIN" genesis gentx validator "100000000000000nscn" --chain-id "$CHAIN_ID" "${KR[@]}" >/dev/null 2>&1
"$OLD_BIN" genesis collect-gentxs --home "$HOME_DIR" >/dev/null 2>&1
GEN="$HOME_DIR/config/genesis.json"
ATT=$("$OLD_BIN" keys show attestor -a "${KR[@]}")
VAL=$("$OLD_BIN" keys show validator --bech val -a "${KR[@]}")
VRF_KEY="$HOME_DIR/config/vrf_key.json"
"$OLD_BIN" vrf keygen --output "$VRF_KEY" --home "$HOME_DIR" >/dev/null || fail "vrf keygen failed"
VRF_PK=$("$OLD_BIN" vrf show --vrf-key-file "$VRF_KEY")
sha256_stdin() { if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi; }
ENT_HASH=$(printf 'v0.12.0 rehearsal: genesis entity attestation' | sha256_stdin)
INITIAL_INPUT=$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')
# A short voting period and a 10-block epoch for the rehearsal, the devnet's cap floor, the
# attestor listed, and a downtime window long enough that the second validator — which has no
# node — is not jailed before it leaves. As on the DevNet, the genesis validator is its own
# attested entity with a VRF key, so it can submit for a round; a round rotates every 2 epochs
# (20 blocks) with a 10-block window.
jq --arg att "$ATT" --arg e "$EPOCH" --arg val "$VAL" --arg pk "$VRF_PK" --arg h "$ENT_HASH" --arg in "$INITIAL_INPUT" \
   '.app_state.gov.params.voting_period = "20s"
    | .app_state.gov.params.expedited_voting_period = "10s"
    | .app_state.stakeengine.params.validator_cap_floor = "200000000000000"
    | .app_state.stakeengine.params.entity_cap_floor = "200000000000000"
    | .app_state.participation.params.epoch_length_blocks = $e
    | .app_state.entityregistry.params.attestors = [$att]
    | .app_state.entityregistry.entities = [{"id": "genesis-entity", "display_name": "genesis-entity",
        "attestation_hash": $h, "attestor": $att, "status": "ENTITY_STATUS_ATTESTED", "attested_height": "1"}]
    | .app_state.entityregistry.members = [{"validator": $val, "entity_id": "genesis-entity",
        "attested_height": "1", "vrf_public_key": $pk, "vrf_key_height": "0"}]
    | .app_state.entityregistry.vrf_key_owners = [{"vrf_public_key": $pk, "validator": $val}]
    | .app_state.randomness.initial_input = $in
    | .app_state.randomness.params = {"rotation_epochs": 2, "window_blocks": "10"}
    | .app_state.slashing.params.signed_blocks_window = "100000"' \
  "$GEN" > "$GEN.tmp" && mv "$GEN.tmp" "$GEN"
VG=$("$OLD_BIN" genesis validate-genesis --home "$HOME_DIR" 2>&1) || fail "genesis does not validate on the old binary: $(tail -3 <<<"$VG")"
sed -i.bak \
  -e 's#^timeout_commit = .*#timeout_commit = "2s"#' \
  -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"${NODE}\"#" \
  -e 's#^laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://127.0.0.1:36656"#' \
  -e 's#^pprof_laddr = .*#pprof_laddr = "127.0.0.1:36060"#' "$HOME_DIR/config/config.toml"
sed -i.bak -e 's#^address = "localhost:9090"#address = "127.0.0.1:39090"#' "$HOME_DIR/config/app.toml"
start_node "$OLD_BIN" "$TMP/old.log"
wait_height 3
ok "the old node is producing blocks (height $(height)); validator $VAL"
REC_BEFORE=$("$OLD_BIN" q validatorregistry validator "$VAL" --node "$NODE" --home "$HOME_DIR" -o json | jq -cS .validator)
eq "$(jq -r '.lockup_duration_seconds' <<<"$REC_BEFORE")" 5184000 "the genesis validator's lock-up before the upgrade (60 days)"
ok "its record before the upgrade: $REC_BEFORE"

# --- 3. the proposal ------------------------------------------------------------
step "Submit MsgSoftwareUpgrade $UPGRADE and vote"
DEPOSIT=$(jq -r '.app_state.gov.params.min_deposit[0] | .amount + .denom' "$GEN")
UPGRADE_H=$(( $(height) + 25 ))
tx "$OLD_BIN" upgrade software-upgrade "$UPGRADE" --upgrade-height "$UPGRADE_H" \
  --title "$UPGRADE" --summary "open validator positions" --deposit "$DEPOSIT" --no-validate --from validator
PROP=$("$OLD_BIN" q gov proposals --node "$NODE" --home "$HOME_DIR" -o json | jq -r '.proposals[-1].id')
ok "proposal $PROP submitted: upgrade $UPGRADE at height $UPGRADE_H"
tx "$OLD_BIN" gov vote "$PROP" yes --from validator
STATUS=""
for _ in $(seq 1 60); do
  STATUS=$("$OLD_BIN" q gov proposal "$PROP" --node "$NODE" --home "$HOME_DIR" -o json | jq -r '.proposal.status')
  [ "$STATUS" = PROPOSAL_STATUS_PASSED ] && break; sleep 2
done
eq "$STATUS" PROPOSAL_STATUS_PASSED "proposal $PROP"

# --- 4. the halt ----------------------------------------------------------------
step "The old node must stop at height $UPGRADE_H"
for _ in $(seq 1 120); do
  grep -q "UPGRADE \"$UPGRADE\" NEEDED at height: $UPGRADE_H" "$TMP/old.log" && break
  kill -0 "$NODE_PID" 2>/dev/null || break
  sleep 1
done
grep -q "UPGRADE \"$UPGRADE\" NEEDED at height: $UPGRADE_H" "$TMP/old.log" \
  || fail "no 'UPGRADE \"$UPGRADE\" NEEDED at height: $UPGRADE_H' in the old node's log"
HALT_H=$(height); sleep 6
eq "$(height)" "$HALT_H" "the old node's height is frozen at the halt"
stop_node
ok "old node stopped"

# --- 5. the new binary on the same home ------------------------------------------
step "Start the NEW binary on the same home"
start_node "$NEW_BIN" "$TMP/new.log"
wait_height $((UPGRADE_H + 3))
kill -0 "$NODE_PID" 2>/dev/null || fail "the new node died"
ok "the new node is past the upgrade height: $(height) > $UPGRADE_H"

Q() { "$NEW_BIN" q "$@" --node "$NODE" --home "$HOME_DIR" -o json; }
step "What the upgrade did: nothing to the records"
eq "$(Q validatorregistry validator "$VAL" | jq -cS .validator)" "$REC_BEFORE" "the genesis validator's record after the upgrade"
eq "$(Q upgrade module_versions validatorregistry | jq -r '.module_versions[0].version')" 2 "x/validatorregistry consensus version"
grep -q "v0.12.0: running self-stake lock-ups keep their recorded expiry" "$TMP/new.log" \
  || fail "the handler's lock-up line is missing from the new node's log"
LOCKLINE=$(sed 's/\x1b\[[0-9;]*m//g' "$TMP/new.log" | grep "v0.12.0: running self-stake lock-ups" | tail -1 | cut -c1-300)
grep -q "count=1" <<<"$LOCKLINE" && ok "handler log: $LOCKLINE" || fail "the handler did not count one running lock: $LOCKLINE"

step "The handler ran its four steps in order"
CLEAN_LOG=$(sed 's/\x1b\[[0-9;]*m//g' "$TMP/new.log")
PREV=0
for m in "v0.12.0: commission bounds in force" "v0.12.0: PS v2 params in force" \
         "v0.12.0: x/selection in stock mode" "v0.12.0: running self-stake lock-ups keep their recorded expiry"; do
  N=$(grep -n -m1 -F "$m" <<<"$CLEAN_LOG" | cut -d: -f1 || true)
  { [ -n "$N" ] && [ "$N" -gt "$PREV" ]; } || fail "the handler's line '$m' is missing or out of order"
  ok "log line $N: $(sed -n "${N}p" <<<"$CLEAN_LOG" | cut -c1-260)"
  PREV=$N
done

step "Commission: the floor 5%, the ceiling 20%"
CB=$(Q stakeengine commission-bounds)
eq "$(jq -r .min_commission_rate <<<"$CB")" 0.050000000000000000 "the floor (x/staking min_commission_rate)"
eq "$(jq -r .max_commission_rate <<<"$CB")" 0.200000000000000000 "the ceiling (x/stakeengine max_commission_rate)"
eq "$(Q staking params | jq -r .params.min_commission_rate)" 0.050000000000000000 "x/staking params: min_commission_rate"
eq "$(Q stakeengine params | jq -r .params.max_commission_rate)" 0.200000000000000000 "x/stakeengine params: max_commission_rate"
eq "$(Q staking validator "$VAL" | jq -r .validator.commission.commission_rates.rate)" 0.100000000000000000 \
  "the genesis validator's rate (10%, inside the bounds: not clamped)"

step "Participation Score v2: x/participation at consensus version 3"
eq "$(Q upgrade module_versions participation | jq -r '.module_versions[0].version')" 3 "x/participation consensus version"
PP=$(Q participation params)
eq "$(jq -r .params.outage_uptime_floor <<<"$PP")" 0.500000000000000000 "outage_uptime_floor"
eq "$(jq -r .params.block_quality_min_expected <<<"$PP")" 3.000000000000000000 "block_quality_min_expected"
eq "$(jq -r .params.epoch_length_blocks <<<"$PP")" "$EPOCH" "the stored epoch length, kept"

# The CometBFT set at height H, and x/selection's mirror after block H (the active-set query),
# each as {operator: power}; the mirror after H is the set CometBFT holds at H + 2. A CometBFT
# validator whose key x/staking does not list is kept, under "not in x/staking: <key>", so the
# comparison fails on it; a set larger than one page fails too.
comet_set() {
  curl -s "http://127.0.0.1:${RPC_PORT}/validators?height=$1&per_page=100" |
    jq -c --argjson keys "$KEYS" '
      if (.result.total | tonumber) != (.result.validators | length)
      then {"paged: validators read": (.result.validators | length), "of": (.result.total | tonumber)}
      else [.result.validators[] as $v
            | (([$keys[] | select(.key == $v.pub_key.value) | .op] | .[0]) // ("not in x/staking: " + $v.pub_key.value)) as $op
            | {($op): ($v.voting_power | tonumber)}] | add
      end'
}
query_set() { Q selection active-set --height "$1" | jq -c '[.validators[] | {(.operator_address): (.power | tonumber)}] | add'; }
mirror_check() { # height H
  KEYS=$(Q staking validators | jq -c '[.validators[] | {op: .operator_address, key: (.consensus_pubkey.key // .consensus_pubkey.value)}]')
  wait_height $(( $1 + 2 ))
  local c q
  c=$(comet_set $(( $1 + 2 )) | jq -S -c .); q=$(query_set "$1" | jq -S -c .)
  [ -n "$q" ] && [ "$q" != null ] || fail "no mirror after block $1"
  eq "$c" "$q" "CometBFT's set at $(( $1 + 2 )) = x/selection's mirror after block $1"
}

step "x/selection: its params as the upgrade sets them, stock mode, the mirror equal to CometBFT's set"
eq "$(Q upgrade module_versions selection | jq -r '.module_versions[0].version')" 1 "x/selection consensus version"
SP=$(Q selection params)
ok "x/selection params: $(jq -c .params <<<"$SP")"
eq "$(jq -r .params.min_seats <<<"$SP")" 1 "min_seats (upgradeV0120Selection's value; the default genesis has 4)"
eq "$(jq -r .params.ranking_seats <<<"$SP")" 53 "ranking_seats"
eq "$(jq -r .params.lottery_seats <<<"$SP")" 22 "lottery_seats"
eq "$(jq -r .params.enabled <<<"$SP")" true "enabled"
AS=$(Q selection active-set)
eq "$(jq -r .mode <<<"$AS")" MODE_STOCK "mode after the upgrade"
eq "$(jq -r .mode_reason <<<"$AS")" "upgrade v0.12.0" "the mode's reason"
mirror_check "$UPGRADE_H"

step "The genesis validator is still locked: its exit request is refused with the unlock time"
tx_refused "$NEW_BIN" validatorregistry request-exit --from validator
grep -q "locked until" <<<"$REFUSAL" && ok "refused: $(cut -c1-200 <<<"$REFUSAL")" || fail "not refused for the lock-up: $REFUSAL"

# --- 6. a validator created after the upgrade ------------------------------------
step "A second validator, created after the upgrade: no lock-up"
SECOND=$("$NEW_BIN" keys show second -a "${KR[@]}")
VAL2=$("$NEW_BIN" keys show second --bech val -a "${KR[@]}")
tx "$NEW_BIN" bank send validator "$SECOND" "$((10000 * SCN))nscn" --from validator
"$NEW_BIN" init second --chain-id "$CHAIN_ID" --home "$TMP/second-node" >/dev/null 2>&1
PK=$("$NEW_BIN" comet show-validator --home "$TMP/second-node")
jq -n --argjson pk "$PK" --arg amt "$((3000 * SCN))nscn" '{pubkey: $pk, amount: $amt, moniker: "second",
  "commission-rate": "0.1", "commission-max-rate": "0.2", "commission-max-change-rate": "0.01", "min-self-delegation": "1"}' \
  >"$TMP/second.json"
tx "$NEW_BIN" staking create-validator "$TMP/second.json" --from second
ok "validator $VAL2 created at height $TX_HEIGHT with 3,000 SCN of its own stake"
eq "$(Q validatorregistry validator "$VAL2" | jq -r '.validator.lockup_duration_seconds // "0"')" 0 "the second validator's lock-up"
tx "$NEW_BIN" entityregistry attest second "Second" "$(printf '0a%.0s' $(seq 1 32))" "$VAL2" --from attestor
wait_height $((TX_HEIGHT + 2))
eq "$(Q validatorregistry validator "$VAL2" | jq -r .validator.status)" STATUS_ACTIVE "the second validator's registry status once attested"
eq "$(Q staking validator "$VAL2" | jq -r '.validator.status')" BOND_STATUS_BONDED "the second validator in x/staking"

step "The second validator asks to exit"
tx "$NEW_BIN" validatorregistry request-exit --from second
REQ_H=$TX_HEIGHT
PENDING=$(Q validatorregistry pending-exits)
eq "$(jq -r '.validators | length' <<<"$PENDING")" 1 "pending exits"
eq "$(jq -r '.validators[0].validator_address' <<<"$PENDING")" "$SECOND" "the pending exit's validator (the registry's account form)"
eq "$(jq -r '.validators[0].exit.requested_height' <<<"$PENDING")" "$REQ_H" "requested_height"
BOUNDARY=$(( (REQ_H / EPOCH + 1) * EPOCH ))
ok "requested at $REQ_H; the next epoch boundary is $BOUNDARY"
tx_refused "$NEW_BIN" staking unbond "$VAL2" "$((1000 * SCN))nscn" --from second
grep -q "exit is pending" <<<"$REFUSAL" && ok "own-stake withdrawal while pending refused: $(cut -c1-160 <<<"$REFUSAL")" \
  || fail "a withdrawal while pending was not refused for the exit: $REFUSAL"

T0_H=$((BOUNDARY + 1))
step "In the first block after the boundary the exit takes effect (T0 = $T0_H); x/staking takes the validator out in T0's EndBlock"
wait_height $((T0_H + 1)) 120
REC2=$(Q validatorregistry validator "$VAL2")
eq "$(jq -r '.validator.exit.effective_height' <<<"$REC2")" "$T0_H" "T0 height (the block after the boundary)"
eq "$(jq -r '.validator.exit.unbonded_amount' <<<"$REC2")" "$((3000 * SCN))" "unbonded_amount (all of its own stake)"
ok "effective_time $(jq -r '.validator.exit.effective_time' <<<"$REC2"), unbonding completes $(jq -r '.validator.exit.unbonding_complete_time' <<<"$REC2")"
eq "$(jq -r '.validator.status' <<<"$REC2")" STATUS_UNBONDING "the registry status after T0"
eq "$(Q staking validator "$VAL2" | jq -r '.validator.status')" BOND_STATUS_UNBONDING "x/staking after T0"
eq "$(Q validatorregistry pending-exits | jq -r '.validators | length')" 0 "pending exits after T0"

step "The own stake is held until T0 + 50 days"
T0=$(jq -r '.validator.exit.effective_time' <<<"$REC2")
RETURN=$(jq -r '.validator.exit.stake_return_time' <<<"$REC2")
UBD_ID=$(jq -r '.validator.exit.unbonding_id' <<<"$REC2")
ok "T0 = $T0 (height $T0_H); recorded return time = $RETURN; held unbonding id = $UBD_ID"
secs() { jq -rn --arg t "$1" '$t | sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601'; }
eq "$(( $(secs "$RETURN") - $(secs "$T0") ))" "$((50 * 24 * 3600))" "return time - T0, in seconds (50 days)"
frac() { sed -n 's/.*\(\.[0-9]*\)Z$/\1/p' <<<"$1"; }
eq "$(frac "$RETURN")" "$(frac "$T0")" "the same sub-second part (exactly 50 days)"
eq "$(jq -r '.validator.exit.stake_returned // false' <<<"$REC2")" false "stake_returned"
HELD=$(Q validatorregistry held-exits)
eq "$(jq -r '.validators | length' <<<"$HELD")" 1 "held exits"
eq "$(jq -r '.validators[0].validator_address' <<<"$HELD")" "$SECOND" "the held exit's validator"
UBD=$(Q staking unbonding-delegation "$SECOND" "$VAL2")
ENTRY=$(jq -c --arg id "$UBD_ID" '.unbond.entries[] | select(.unbonding_id == $id)' <<<"$UBD")
[ -n "$ENTRY" ] || fail "x/staking has no unbonding entry $UBD_ID for $SECOND: $(jq -c . <<<"$UBD" | cut -c1-300)"
eq "$(jq -r '.unbonding_on_hold_ref_count' <<<"$ENTRY")" 1 "x/staking's hold count on entry $UBD_ID"
eq "$(jq -r '.balance' <<<"$ENTRY")" "$((3000 * SCN))" "the held entry's balance"
eq "$(jq -r '.creation_height' <<<"$ENTRY")" "$T0_H" "the held entry's creation height (T0)"
ok "x/staking's entry matures at $(jq -r '.completion_time' <<<"$ENTRY") (21 days) and stays held until $RETURN"
tx_refused "$NEW_BIN" staking cancel-unbond "$VAL2" "$((3000 * SCN))nscn" "$T0_H" --from second
grep -q "exit has taken effect" <<<"$REFUSAL" && ok "cancelling the held unbonding refused: $(cut -c1-160 <<<"$REFUSAL")" \
  || fail "a cancellation of the held entry was not refused for the exit: $REFUSAL"

step "Rewards: a decision for the epoch that closed at the boundary, the block before T0, none after it"
CLOSING=$(( BOUNDARY / EPOCH ))
SNAP=$(Q rewards snapshot "$VAL2" "$CLOSING") || fail "no reward decision for epoch $CLOSING, which closed at the boundary"
ok "epoch $CLOSING (closed at the boundary): eligible=$(jq -r '.snapshot.eligible // false' <<<"$SNAP") reason=$(jq -r '.snapshot.reason' <<<"$SNAP")"
wait_height $((BOUNDARY + EPOCH + 1)) 120
if Q rewards snapshot "$VAL2" "$((CLOSING + 1))" >/dev/null 2>&1; then
  fail "epoch $((CLOSING + 1)) has a reward decision for a validator that left at T0"
fi
ok "epoch $((CLOSING + 1)): no reward decision (the validator is out of the set)"
Q rewards snapshot "$VAL" "$((CLOSING + 1))" >/dev/null || fail "the genesis validator has no decision for epoch $((CLOSING + 1))"
ok "the genesis validator, which stayed, has its decision for epoch $((CLOSING + 1))"

# --- 7. a selection rotation on the upgraded chain ----------------------------------
step "The genesis validator submits its VRF output for the next round"
ROUND=$(Q randomness round)
R_ROT=$(jq -r '.round.rotation_height // 0' <<<"$ROUND")
if [ "$R_ROT" -le $(( $(height) + 5 )) ]; then # too close to submit in time: take the next round
  wait_height $(( R_ROT + 1 )) 120
  ROUND=$(Q randomness round)
  R_ROT=$(jq -r '.round.rotation_height // 0' <<<"$ROUND")
fi
R_NUM=$(jq -r .round.number <<<"$ROUND")
R_OPEN=$(jq -r '.round.window_open_height // 0' <<<"$ROUND")
[ "$R_ROT" -gt 0 ] && [ "$R_OPEN" -gt 0 ] || fail "round $R_NUM is not scheduled: $(jq -c . <<<"$ROUND" | cut -c1-300)"
ok "round $R_NUM: window opens at $R_OPEN, rotation at $R_ROT"
wait_height "$R_OPEN" 120
for _ in $(seq 1 60); do
  Q randomness draw "$R_NUM" >/dev/null 2>&1 && break
  "$NEW_BIN" tx randomness submit-vrf --vrf-key-file "$VRF_KEY" --from validator "${KR[@]}" \
    --chain-id "$CHAIN_ID" --node "$NODE" --gas auto --gas-adjustment 1.5 --fees 0nscn -y >>"$TMP/submit.log" 2>&1 || true
  sleep 2
done
eq "$(Q randomness draw "$R_NUM" | jq -r .draw.outcome)" DRAW_OUTCOME_DRAWN "round $R_NUM"

step "x/selection rotates at height $R_ROT: the genesis validator seated by ranking at its VP power"
wait_height $(( R_ROT + 1 ))
ROT=$(Q selection rotation "$R_NUM")
ok "rotation $R_NUM: $(jq -c '.rotation | {round, height, outcome, reason, cap_met, seats}' <<<"$ROT" | cut -c1-400)"
eq "$(jq -r .rotation.outcome <<<"$ROT")" ROTATION_OUTCOME_APPLIED "rotation $R_NUM"
eq "$(jq -r .rotation.height <<<"$ROT")" "$R_ROT" "the rotation's height"
eq "$(jq -r '.rotation.seats | length' <<<"$ROT")" 1 "seats"
eq "$(jq -r '.rotation.seats[0].operator_address' <<<"$ROT")" "$VAL" "the seated validator"
eq "$(jq -r '.rotation.seats[0].kind' <<<"$ROT")" SEAT_KIND_RANKING "its seat"
AS=$(Q selection active-set)
eq "$(jq -r .mode <<<"$AS")" MODE_SELECTED "mode after the rotation"
# The seat's consensus power is its VP over x/staking's power reduction (10^6, the SDK default,
# which this chain keeps), not its stake: CometBFT's power at R_ROT + 2 against the rotation's VP
# and the active-set query's, with the stock power from x/staking printed for contrast.
PR=1000000
SEAT_VP=$(jq -r '.rotation.seats[0].vp' <<<"$ROT")
eq "$(jq -r --arg v "$VAL" '.validators[] | select(.operator_address == $v) | .vp' <<<"$AS")" "$SEAT_VP" \
  "the seat's VP in the active-set query = the rotation's"
wait_height $(( R_ROT + 2 ))
VALKEY=$(Q staking validator "$VAL" | jq -r '.validator.consensus_pubkey.key // .validator.consensus_pubkey.value')
COMET_P=$(curl -s "http://127.0.0.1:${RPC_PORT}/validators?height=$(( R_ROT + 2 ))&per_page=100" |
  jq -r --arg k "$VALKEY" '[.result.validators[] | select(.pub_key.value == $k) | .voting_power] | .[0] // "absent"')
eq "$COMET_P" "$(( SEAT_VP / PR ))" "the seat's CometBFT power at $(( R_ROT + 2 )) = its VP / 10^6"
ok "its stock power (x/staking tokens / 10^6), for contrast: $(( $(Q staking validator "$VAL" | jq -r .validator.tokens) / PR ))"
mirror_check "$R_ROT"

step "Two more epochs past the rotation, each closed with PS v2"
END_H=$(( R_ROT + 2 * EPOCH + 1 ))
wait_height "$END_H"
for e in $(( R_ROT / EPOCH + 1 )) $(( R_ROT / EPOCH + 2 )); do
  S=$(Q participation snapshot "$VAL" "$e") || fail "no PS snapshot of the genesis validator for epoch $e"
  eq "$(jq -r .snapshot.ps_version <<<"$S")" 2 "epoch $e: ps_version"
  ok "epoch $e: ps $(jq -r .snapshot.ps <<<"$S"), computed_score $(jq -r .snapshot.computed_score <<<"$S")"
done
H_END=$(height)
mirror_check $(( H_END - 2 ))

step "No block from the upgrade to $H_END carries selection_step_failed"
FAILED=0
for h in $(seq "$UPGRADE_H" "$H_END"); do
  n=$(curl -s "http://127.0.0.1:${RPC_PORT}/block_results?height=$h" | jq -r --arg h "$h" \
    'if .result.height == $h then ([.result.finalize_block_events[]? | select(.type == "selection_step_failed")] | length) else "unread" end')
  [ "$n" != unread ] || fail "block_results of height $h could not be read"
  [ "$n" = 0 ] || { FAILED=$((FAILED + 1)); ok "height $h: $n selection_step_failed event(s)"; }
done
eq "$FAILED" 0 "blocks with selection_step_failed, heights $UPGRADE_H-$H_END"

step "The chain keeps producing blocks on the new binary"
H1=$(height); wait_height $((H1 + 3)); ok "height $H1 -> $(height)"
step "Rehearsal complete: $OLD_REF -> $UPGRADE in place"
