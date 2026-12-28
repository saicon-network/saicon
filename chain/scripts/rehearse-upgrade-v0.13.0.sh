#!/usr/bin/env bash
# Local single-validator rehearsal of the v0.13.0 governance upgrade.
# No external peers. Build the old binary from tracked chain files only.
set -euo pipefail
source "$(dirname "$0")/lib-narrate.sh"

OLD_REF="${OLD_REF:-5a962e6}"
CHAIN_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_DIR="$(git -C "$CHAIN_DIR" rev-parse --show-toplevel)"
CHAIN_ID=saicon-rehearse-1
UPGRADE=v0.13.0
RPC_PORT=36657
NODE="tcp://127.0.0.1:${RPC_PORT}"
EPOCH=10
umask 077
TMP="$(mktemp -d "${TMPDIR:-/tmp}/saicon-rehearse-v013.XXXXXX")"
HOME_DIR="$TMP/home"
OLD_BIN="$TMP/old/saicond"
NEW_BIN="$TMP/new/saicond"
WORKTREE="$TMP/old-src"
NODE_PID=""

stop_node() {
  [ -n "$NODE_PID" ] || return 0
  if kill -0 "$NODE_PID" 2>/dev/null; then
    case "$(ps -p "$NODE_PID" -o command=)" in
      *"$HOME_DIR"*) kill "$NODE_PID" 2>/dev/null || true ;;
      *) fail "unexpected node process" ;;
    esac
  fi
  wait "$NODE_PID" 2>/dev/null || true
  NODE_PID=""
}
cleanup() {
  stop_node
  if [ "${KEEP:-0}" = 1 ]; then
    echo "Local rehearsal files: $TMP" >&2
  else
    rm -rf -- "$TMP"
  fi
}
trap cleanup EXIT

# --- helpers ------------------------------------------------------------------
KR=(--keyring-backend test --home "$HOME_DIR")
TXF=(--chain-id "$CHAIN_ID" --node "$NODE" --fees 0nscn --gas 600000 -y -o json)

height() { curl -s "http://127.0.0.1:${RPC_PORT}/status" | jq -r '.result.sync_info.latest_block_height' 2>/dev/null || echo 0; }
wait_height() { # target [max seconds, default 180]
  local h=0
  for _ in $(seq 1 "${2:-180}"); do
    kill -0 "$NODE_PID" 2>/dev/null || fail "node exited before height $1"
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
  out=$("$bin" tx "$@" "${KR[@]}" "${TXF[@]}" 2>"$TMP/tx.err") || fail "tx broadcast failed"
  [ "$(jq -r '.code // 1' <<<"$out")" = 0 ] || fail "tx refused at CheckTx: $(jq -r '.raw_log // .' <<<"$out")"
  r=$(tx_result "$bin" "$(jq -r .txhash <<<"$out")")
  [ "$(jq -r '.code // 99' <<<"$r")" = 0 ] || fail "tx failed in the block: $(jq -r '.raw_log // "not in a block"' <<<"$r")"
}
start_node() { # bin logfile
  "$1" start --home "$HOME_DIR" --minimum-gas-prices 0nscn --api.enable=false --grpc.enable=false >"$2" 2>&1 &
  NODE_PID=$!
}
eq() { [ "$1" = "$2" ] && ok "$3: $1" || fail "$3: got '$1', want '$2'"; }

# --- 1. the two binaries ------------------------------------------------------
step "Build the old binary ($OLD_REF) and the new one (this tree)"
git -C "$REPO_DIR" rev-parse --verify --quiet "${OLD_REF}^{commit}" >/dev/null || fail "OLD_REF '$OLD_REF' is not a commit/tag of this repository"
mkdir -p "$WORKTREE"
git -C "$REPO_DIR" archive "$OLD_REF" chain | tar -x -C "$WORKTREE"
mkdir -p "$TMP/old" "$TMP/new"
(cd "$WORKTREE/chain" && go build -o "$OLD_BIN" ./cmd/saicond) || fail "building $OLD_REF failed"
(cd "$CHAIN_DIR" && go build -o "$NEW_BIN" ./cmd/saicond) || fail "building the current tree failed"
ok "old: $OLD_REF ($(git -C "$REPO_DIR" rev-parse --short "$OLD_REF^{commit}"))   new: current tree ($(git -C "$REPO_DIR" rev-parse --short HEAD))"

# --- 2. a single-node chain on the old binary ---------------------------------
step "A single-node chain on the old binary"
"$OLD_BIN" init rehearse --chain-id "$CHAIN_ID" --default-denom nscn --home "$HOME_DIR" >/dev/null 2>&1
"$OLD_BIN" keys add validator "${KR[@]}" --no-backup >/dev/null 2>&1
"$OLD_BIN" keys add attestor "${KR[@]}" --no-backup >/dev/null 2>&1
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
ENT_HASH=$(printf 'v0.13.0 rehearsal: genesis entity attestation' | sha256_stdin)
# Accelerate voting and closes while preserving the one-validator topology.
INITIAL_INPUT=$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')
jq --arg att "$ATT" --arg e "$EPOCH" --arg val "$VAL" --arg pk "$VRF_PK" --arg h "$ENT_HASH" --arg in "$INITIAL_INPUT" \
   '.app_state.gov.params.voting_period = "8s"
    | .app_state.gov.params.expedited_voting_period = "4s"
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
"$OLD_BIN" genesis validate-genesis --home "$HOME_DIR" >"$TMP/validate.log" 2>&1 || fail "invalid genesis"
sed -i.bak \
  -e 's#^pex = .*#pex = false#' \
  -e 's#^timeout_commit = .*#timeout_commit = "500ms"#' \
  -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"${NODE}\"#" \
  -e 's#^laddr = "tcp://0.0.0.0:26656"#laddr = "tcp://127.0.0.1:36656"#' \
  -e 's#^pprof_laddr = .*#pprof_laddr = "127.0.0.1:36060"#' "$HOME_DIR/config/config.toml"
sed -i.bak -e 's#^address = "localhost:9090"#address = "127.0.0.1:39090"#' "$HOME_DIR/config/app.toml"
start_node "$OLD_BIN" "$TMP/old.log"
wait_height 21
# --- 3. the proposal ------------------------------------------------------------
step "Submit MsgSoftwareUpgrade $UPGRADE and vote"
DEPOSIT=$(jq -r '.app_state.gov.params.min_deposit[0] | .amount + .denom' "$GEN")
UPGRADE_H=$(( $(height) + 35 ))
tx "$OLD_BIN" upgrade software-upgrade "$UPGRADE" --upgrade-height "$UPGRADE_H" \
  --title "$UPGRADE" --summary "network hardening" --deposit "$DEPOSIT" --no-validate --from validator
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
eq "$(Q upgrade module_versions participation | jq -r '.module_versions[0].version')" 4 "participation consensus version"
grep -q 'v0.13.0: epoch counter' "$TMP/new.log" || fail "missing migration log"
FIRST=$(( (UPGRADE_H + EPOCH - 1) / EPOCH * EPOCH ))
ID=$(( FIRST / EPOCH ))
wait_height $((FIRST + 1))
eq "$(Q participation params --height $((FIRST-1)) | jq -r .last_closed_epoch)" "$((ID-1))" "last id before first close"
eq "$(Q participation params --height "$FIRST" | jq -r .last_closed_epoch)" "$ID" "first id"
eq "$(Q participation params --height "$FIRST" | jq -r .last_close_height)" "$FIRST" "first close height"
Q rewards snapshot "$VAL" "$ID" | jq -e '.snapshot.eligible and (.snapshot.amount | test("^[1-9][0-9]*nscn$"))' >/dev/null || fail "first close unpaid"
ok "First close paid for epoch $ID"

AUTH=$(Q auth module-accounts | jq -er '.accounts[] | (.value // .) | select(.name=="gov") | .address')
propose() {
  local module=$1 url=$2 params=$3 want=$4 id result status
  jq -n --arg url "$url" --arg auth "$AUTH" --argjson params "$params" --arg deposit "$DEPOSIT" \
    '{messages:[{"@type":$url,authority:$auth,params:$params}],deposit:$deposit,title:"Change parameters",summary:"Local governance rehearsal",metadata:""}' >"$TMP/proposal.json"
  tx "$NEW_BIN" gov submit-proposal "$TMP/proposal.json" --from validator
  id=$(Q gov proposals | jq -er '.proposals[-1].id')
  tx "$NEW_BIN" gov vote "$id" yes --from validator
  for _ in $(seq 1 50); do
    result=$(Q gov proposal "$id")
    status=$(jq -r '.proposal.status' <<<"$result")
    case "$status" in PROPOSAL_STATUS_VOTING_PERIOD) sleep 1 ;; *) break ;; esac
  done
  eq "$status" "PROPOSAL_STATUS_$want" "$module proposal $id"
  if [ "$want" = FAILED ]; then
    jq -e '.proposal.failed_reason | contains("unbonding_time")' <<<"$result" >/dev/null || fail "wrong rejection reason"
  fi
}
step "Raise the epoch length"
propose participation /chain.participation.v1.MsgUpdateParams "$(Q participation params | jq -c '.params | .epoch_length_blocks="20"')" PASSED
PP=$(Q participation params)
eq "$(jq -r .params.epoch_length_blocks <<<"$PP")" 20 "new length"
LAST=$(jq -r .last_closed_epoch <<<"$PP")
CLOSE=$(jq -r .last_close_height <<<"$PP")
for i in 1 2; do
  CLOSE=$(( (CLOSE / 20 + 1) * 20 ))
  wait_height $((CLOSE + 1))
  PP=$(Q participation params --height "$CLOSE")
  eq "$(jq -r .last_closed_epoch <<<"$PP")" "$((LAST+i))" "continuous epoch id"
  eq "$(jq -r .last_close_height <<<"$PP")" "$CLOSE" "close height"
done
step "Reject a shorter withdrawal period at execution"
propose staking /cosmos.staking.v1beta1.MsgUpdateParams "$(Q staking params | jq -c '.params | .unbonding_time="1728000s"')" FAILED
eq "$(Q staking params | jq -r .params.unbonding_time)" 504h0m0s "unchanged withdrawal period"
H_END=$(height)
step "No block from genesis to $H_END carries selection_step_failed"
FAILED=0
for h in $(seq 1 "$H_END"); do
  n=$(curl -s "http://127.0.0.1:${RPC_PORT}/block_results?height=$h" | jq -r --arg h "$h" \
    'if .result.height == $h then ([.result.finalize_block_events[]? | select(.type == "selection_step_failed")] | length) else "unread" end')
  [ "$n" != unread ] || fail "block_results of height $h could not be read"
  [ "$n" = 0 ] || { FAILED=$((FAILED + 1)); ok "height $h: $n selection_step_failed event(s)"; }
done
eq "$FAILED" 0 "blocks with selection_step_failed, heights 1-$H_END"

step "The chain keeps producing blocks on the new binary"
H1=$(height); wait_height $((H1 + 3)); ok "height $H1 -> $(height)"
step "Rehearsal complete: $OLD_REF -> $UPGRADE in place"
