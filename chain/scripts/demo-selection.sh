#!/usr/bin/env bash
# demo-selection.sh — S11 W3: active-set selection with VP in consensus, on a live
# five-validator network.
#   1. five validators of equal stake, each its own attested entity with a VRF key bound in
#      genesis; a short cadence (epoch 5 blocks, a round every 2 epochs, a 10-block window),
#      small seat counts (3 ranking seats + 1 lottery seat, min_seats 1, change cap 0.33) and
#      a short downtime window (20 blocks, half to be signed)
#   2. the chain starts in stock mode: CometBFT holds all five at their stock power
#   3. every validator submits its VRF output for round 2; the round is DRAWN at height 40 and
#      x/selection rotates: three seats by WARP, one drawn among the other two entities, the
#      fifth validator leaves (a fifth of the power, inside the 0.33 cap)
#   4. CometBFT's /validators equals `saicond q selection active-set`: the same four
#      validators at their VP power, the fifth absent
#   5. the network keeps producing blocks on the new set
#   6. faults: the unseated validator's node is stopped, and blocks continue; then a seated
#      validator's node is stopped, x/slashing jails it for downtime, x/selection ejects its
#      seat in that block, CometBFT drops it two blocks later, and blocks continue on three
# Every step asserts; exit != 0 on any mismatch.
#
# Runs natively, without Docker, on 127.0.0.1 ports 47600-47643, in a temporary home.
# Binds fixed ports: run it under the S11 heavy-job lock when other runs share the machine.
#   bash ./scripts/demo-selection.sh
#   KEEP=1 bash ./scripts/demo-selection.sh    # keep the temp dir (homes, logs, binary)
set -euo pipefail
source "$(dirname "$0")/lib-narrate.sh"

CHAIN_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHAIN_ID=saicon-demo-selection-1
N=5
TMP="$(mktemp -d "${TMPDIR:-/tmp}/saicon-demo-selection.XXXXXX")"
BIN="$TMP/saicond"
PIDS=()
# STOPPED[i] = 1 once the demo has stopped node i; RPCN is the node every query goes to.
STOPPED=()
RPCN=0

# Node i's ports: p2p, rpc, grpc, pprof.
port() { echo $((47600 + $1 * 10 + $2)); }
home() { echo "$TMP/n$1"; }
rpc() { echo "tcp://127.0.0.1:$(port "$1" 1)"; }

cleanup() {
  local rc=$?
  # A node the demo stopped is skipped: its PID may belong to another process by now.
  local i pid
  for i in ${PIDS[@]+"${!PIDS[@]}"}; do
    [ "${STOPPED[i]:-0}" = 1 ] || kill "${PIDS[i]}" 2>/dev/null || true
  done
  for i in ${PIDS[@]+"${!PIDS[@]}"}; do
    [ "${STOPPED[i]:-0}" = 1 ] && continue
    pid="${PIDS[i]}"
    for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
    kill -9 "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  done
  if [ "$rc" != 0 ]; then
    for i in $(seq 0 $((N - 1))); do
      [ -f "$TMP/node$i.log" ] && { printf '\n--- tail of node%s.log ---\n' "$i" >&2; tail -n 15 "$TMP/node$i.log" | cut -c1-300 >&2; }
    done
  fi
  if [ "${KEEP:-0}" = 1 ]; then echo "kept: $TMP" >&2; else rm -rf "$TMP"; fi
}
trap cleanup EXIT

KR() { echo --keyring-backend test --home "$(home "$1")"; }
Q() { "$BIN" q "$@" --node "$(rpc "$RPCN")" --home "$(home 0)" -o json; }
eq() { [ "$1" = "$2" ] && ok "$3: $1" || fail "$3: got '$1', want '$2'"; }
sha256_stdin() { if command -v sha256sum >/dev/null 2>&1; then sha256sum | cut -d' ' -f1; else shasum -a 256 | cut -d' ' -f1; fi; }
height() { curl -s "http://127.0.0.1:$(port "$RPCN" 1)/status" | jq -r '.result.sync_info.latest_block_height' 2>/dev/null || echo 0; }
wait_height() { # target
  local h=0
  for _ in $(seq 1 300); do
    h=$(height); [ "${h:-0}" -ge "$1" ] 2>/dev/null && return 0
    for i in $(seq 0 $((N - 1))); do
      [ "${STOPPED[i]:-0}" = 1 ] && continue
      kill -0 "${PIDS[i]}" 2>/dev/null || fail "node $i exited (pid ${PIDS[i]})"
    done
    sleep 1
  done
  fail "the network did not reach height $1 (last seen: ${h:-none})"
}

# --- 1. binary, keys, genesis -------------------------------------------------------
step "Build saicond from this tree"
(cd "$CHAIN_DIR" && go build -o "$BIN" ./cmd/saicond) || fail "building saicond failed"
ok "$("$BIN" version 2>&1 | head -n 1) ($(git -C "$CHAIN_DIR" rev-parse --short HEAD))"

step "Five validators of equal stake, each its own entity with a VRF key bound in genesis"
VALOPER=(); VRF_PK=()
for i in $(seq 0 $((N - 1))); do
  # shellcheck disable=SC2046
  "$BIN" init "node$i" --chain-id "$CHAIN_ID" --default-denom nscn --home "$(home "$i")" >/dev/null 2>&1
  # shellcheck disable=SC2046
  "$BIN" keys add validator $(KR "$i") --no-backup >/dev/null 2>&1
  # shellcheck disable=SC2046
  VALOPER[i]="$("$BIN" keys show validator --bech val -a $(KR "$i"))"
  "$BIN" vrf keygen --output "$(home "$i")/config/vrf_key.json" --home "$(home "$i")" >/dev/null
  VRF_PK[i]="$("$BIN" vrf show --vrf-key-file "$(home "$i")/config/vrf_key.json")"
done
# shellcheck disable=SC2046
"$BIN" keys add attestor $(KR 0) --no-backup >/dev/null 2>&1
# shellcheck disable=SC2046
ATTESTOR="$("$BIN" keys show attestor -a $(KR 0))"
# shellcheck disable=SC2046
"$BIN" genesis add-genesis-account attestor 100000000000nscn $(KR 0)
for i in $(seq 0 $((N - 1))); do
  # shellcheck disable=SC2046
  ADDR="$("$BIN" keys show validator -a $(KR "$i"))"
  # 2,000,000 SCN each: the five stay under the 21,000,000 SCN maximum supply.
  "$BIN" genesis add-genesis-account "$ADDR" 200000000000000nscn --home "$(home 0)"
done
GEN="$(home 0)/config/genesis.json"
mkdir -p "$(home 0)/config/gentx"
for i in $(seq 0 $((N - 1))); do
  [ "$i" = 0 ] || cp "$GEN" "$(home "$i")/config/genesis.json"
  # 1,000,000 SCN each.
  # shellcheck disable=SC2046
  "$BIN" genesis gentx validator 100000000000000nscn --chain-id "$CHAIN_ID" $(KR "$i") \
    --output-document "$(home 0)/config/gentx/gentx-$i.json" >/dev/null 2>&1
done
"$BIN" genesis collect-gentxs --home "$(home 0)" >/dev/null 2>&1

ENTITIES='[]'; MEMBERS='[]'; OWNERS='[]'
for i in $(seq 0 $((N - 1))); do
  H="$(printf 'S11 demo entity %s: genesis attestation' "$i" | sha256_stdin)"
  ENTITIES="$(jq -c --arg id "entity-$i" --arg h "$H" --arg att "$ATTESTOR" \
    '. + [{"id":$id,"display_name":$id,"attestation_hash":$h,"attestor":$att,"status":"ENTITY_STATUS_ATTESTED","attested_height":"1"}]' <<<"$ENTITIES")"
  MEMBERS="$(jq -c --arg id "entity-$i" --arg v "${VALOPER[i]}" --arg pk "${VRF_PK[i]}" \
    '. + [{"validator":$v,"entity_id":$id,"attested_height":"1","vrf_public_key":$pk,"vrf_key_height":"0"}]' <<<"$MEMBERS")"
  OWNERS="$(jq -c --arg v "${VALOPER[i]}" --arg pk "${VRF_PK[i]}" '. + [{"vrf_public_key":$pk,"validator":$v}]' <<<"$OWNERS")"
done
INITIAL_INPUT="$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')"
jq --arg att "$ATTESTOR" --argjson ents "$ENTITIES" --argjson mems "$MEMBERS" --argjson owners "$OWNERS" --arg in "$INITIAL_INPUT" \
   '.app_state.stakeengine.params.validator_cap_floor = "200000000000000"
    | .app_state.stakeengine.params.entity_cap_floor = .app_state.stakeengine.params.validator_cap_floor
    | .app_state.entityregistry.params.attestors = [$att]
    | .app_state.entityregistry.entities = $ents
    | .app_state.entityregistry.members = $mems
    | .app_state.entityregistry.vrf_key_owners = $owners
    | .app_state.randomness.initial_input = $in
    | .app_state.participation.params.epoch_length_blocks = "5"
    | .app_state.randomness.params = {"rotation_epochs": 2, "window_blocks": "10"}
    | .app_state.slashing.params.signed_blocks_window = "20"
    | .app_state.slashing.params.min_signed_per_window = "0.500000000000000000"
    | .app_state.selection.params = {"enabled": true, "ranking_seats": 3, "lottery_seats": 1, "min_seats": 1, "max_power_change": "0.330000000000000000"}' \
  "$GEN" > "$GEN.tmp" && mv "$GEN.tmp" "$GEN"
"$BIN" genesis validate-genesis --home "$(home 0)" >/dev/null 2>&1 || fail "the genesis does not validate"
for i in $(seq 1 $((N - 1))); do cp "$GEN" "$(home "$i")/config/genesis.json"; done
ok "validators: ${VALOPER[*]}"
ok "selection: 3 ranking + 1 lottery seat, min_seats 1, change cap 0.33; downtime: 11 of 20 blocks missed jails"

PEERS=""
for i in $(seq 0 $((N - 1))); do
  ID="$("$BIN" comet show-node-id --home "$(home "$i")")"
  PEERS="${PEERS:+$PEERS,}$ID@127.0.0.1:$(port "$i" 0)"
done
for i in $(seq 0 $((N - 1))); do
  C="$(home "$i")/config"
  sed -i.bak \
    -e 's#^timeout_commit = .*#timeout_commit = "1s"#' \
    -e "s#^laddr = \"tcp://127.0.0.1:26657\"#laddr = \"$(rpc "$i")\"#" \
    -e "s#^laddr = \"tcp://0.0.0.0:26656\"#laddr = \"tcp://127.0.0.1:$(port "$i" 0)\"#" \
    -e "s#^pprof_laddr = .*#pprof_laddr = \"127.0.0.1:$(port "$i" 3)\"#" \
    -e "s#^persistent_peers = .*#persistent_peers = \"$PEERS\"#" \
    -e 's#^allow_duplicate_ip = .*#allow_duplicate_ip = true#' \
    -e 's#^addr_book_strict = .*#addr_book_strict = false#' "$C/config.toml"
  sed -i.bak -e "s#^address = \"localhost:9090\"#address = \"127.0.0.1:$(port "$i" 2)\"#" "$C/app.toml"
done

# --- 2. stock mode ---------------------------------------------------------------------
step "Start the five nodes"
for i in $(seq 0 $((N - 1))); do
  "$BIN" start --home "$(home "$i")" --minimum-gas-prices 0nscn --api.enable=false >"$TMP/node$i.log" 2>&1 &
  PIDS+=($!)
done
wait_height 3
ok "the network is producing blocks (height $(height))"

# operator -> CometBFT pub key (base64), from x/staking.
KEYS="$(Q staking validators | jq -c '[.validators[] | {op: .operator_address, key: (.consensus_pubkey.key // .consensus_pubkey.value)}]')"
eq "$(jq '[.[] | select(.key != null)] | length' <<<"$KEYS")" "$N" "bonded validators with a consensus key"
# The CometBFT set at height H as {operator: power}.
comet_set() {
  curl -s "http://127.0.0.1:$(port "$RPCN" 1)/validators?height=$1&per_page=100" |
    jq -c --argjson keys "$KEYS" '[.result.validators[] as $v | $keys[] | select(.key == $v.pub_key.value) | {(.op): ($v.voting_power | tonumber)}] | add'
}
# x/selection's set after EndBlock H as {operator: power}.
query_set() { Q selection active-set --height "$1" | jq -c '[.validators[] | {(.operator_address): (.power | tonumber)}] | add'; }

AS="$(Q selection active-set)"
eq "$(jq -r .mode <<<"$AS")" MODE_STOCK "mode before the first rotation"
eq "$(jq -c '[.validators[].power] | unique' <<<"$AS")" '["100000000"]' "every validator at its stock power (1,000,000 SCN / 10^6)"
H0=$(height)
eq "$(comet_set "$H0" | jq -S -c .)" "$(query_set "$((H0 - 2))" | jq -S -c .)" "CometBFT's set at $H0 = the query's set two blocks earlier"

# --- 3. round 2 -----------------------------------------------------------------------------
step "Every validator submits its VRF output for round 2 (window from height 30)"
wait_height 29
for _ in $(seq 1 120); do
  "$BIN" q randomness draw 2 --node "$(rpc 0)" --home "$(home 0)" -o json >/dev/null 2>&1 && break
  for i in $(seq 0 $((N - 1))); do
    # shellcheck disable=SC2046
    "$BIN" tx randomness submit-vrf --vrf-key-file "$(home "$i")/config/vrf_key.json" --from validator $(KR "$i") \
      --chain-id "$CHAIN_ID" --node "$(rpc "$i")" --gas auto --gas-adjustment 1.5 --fees 0nscn -y >>"$TMP/submit.log" 2>&1 || true
  done
  sleep 2
done
D2="$(Q randomness draw 2)"
eq "$(jq -r .draw.outcome <<<"$D2")" DRAW_OUTCOME_DRAWN "round 2"

step "x/selection rotates at height 40"
wait_height 43
ROT="$(Q selection rotation 2)"
jq -c '.rotation | {round, height, outcome, reason, seed, drawn, held_over, deferred, in_share, out_share, cap_met, seats}' <<<"$ROT" >&2
eq "$(jq -r .rotation.outcome <<<"$ROT")" ROTATION_OUTCOME_APPLIED "rotation 2"
eq "$(jq -r .rotation.height <<<"$ROT")" 40 "rotation height"
eq "$(jq -r .rotation.seed <<<"$ROT")" "$(jq -r .draw.seed <<<"$D2")" "the rotation's seed is x/randomness's round 2 seed"
eq "$(jq -r .rotation.cap_met <<<"$ROT")" true "change cap met"
eq "$(jq -r '.rotation.seats | length' <<<"$ROT")" 4 "seats"
eq "$(jq -r '[.rotation.seats[].kind] | sort | join(",")' <<<"$ROT")" "SEAT_KIND_LOTTERY,SEAT_KIND_RANKING,SEAT_KIND_RANKING,SEAT_KIND_RANKING" "seat kinds"
OUT="$(jq -r --argjson keys "$KEYS" '[.rotation.seats[].operator_address] as $s | [$keys[].op | select(. as $o | $s | index($o) | not)] | .[0]' <<<"$ROT")"
ok "left the set: $OUT"

# --- 4. CometBFT holds the query's set ---------------------------------------------------------
step "CometBFT's /validators equals the active-set query"
AS="$(Q selection active-set --height 41)"
eq "$(jq -r .mode <<<"$AS")" MODE_SELECTED "mode"
QSET="$(query_set 41 | jq -S -c .)"
CSET="$(comet_set 43 | jq -S -c .)"
printf 'query (after EndBlock 41): %s\nCometBFT (height 43):     %s\n' "$QSET" "$CSET" >&2
eq "$CSET" "$QSET" "the set and the powers"
eq "$(jq -r --arg o "$OUT" 'has($o)' <<<"$CSET")" false "the validator that left has no power in CometBFT"
eq "$(jq -c '[.[] | select(. >= 100000000)] | length' <<<"$CSET")" 0 "every seat at its VP power, below the stock 100000000"
eq "$(comet_set 39 | jq -c 'length')" "$N" "before the rotation CometBFT held all five"

# --- 5. blocks after -----------------------------------------------------------------------------
step "The network keeps producing blocks on the new set"
wait_height 48
ok "height $(height)"
COMMIT="$(curl -s "http://127.0.0.1:$(port 0 1)/commit?height=47")"
eq "$(jq -r '.result.signed_header.commit.signatures | length' <<<"$COMMIT")" 4 "validators in the commit of block 47"
SIGNED="$(jq -r '[.result.signed_header.commit.signatures[] | select(.block_id_flag == 2)] | length' <<<"$COMMIT")"
[ "$SIGNED" -ge 3 ] && ok "signed by $SIGNED of the 4" || fail "block 47 signed by $SIGNED of the 4"

# --- 6. faults -------------------------------------------------------------------------------------
idx_of() { local i; for i in $(seq 0 $((N - 1))); do [ "${VALOPER[i]}" = "$1" ] && { echo "$i"; return 0; }; done; fail "unknown operator $1"; }
# stop_node i: stops the node this script started as node i, by the PID it recorded for it.
stop_node() {
  local pid="${PIDS[$1]}"
  kill -0 "$pid" 2>/dev/null || fail "node $1 (pid $pid) is not running"
  kill "$pid"
  for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
  kill -0 "$pid" 2>/dev/null && fail "node $1 (pid $pid) did not stop"
  wait "$pid" 2>/dev/null || true
  STOPPED[$1]=1
}
OUT_IDX=$(idx_of "$OUT")
# The seated validator to stop: the one with the least CometBFT power (the last index on a tie).
HS=$(height)
SEATED="$(comet_set "$HS")"
X="$(jq -r 'to_entries | sort_by(.value) | .[0].key' <<<"$SEATED")"
X_IDX=$(idx_of "$X")
for i in $(seq 0 $((N - 1))); do
  [ "$i" != "$OUT_IDX" ] && [ "$i" != "$X_IDX" ] && { RPCN=$i; break; }
done
ok "queries go to node $RPCN from here on (a seated node that keeps running)"

step "Stop the unseated validator's node: blocks continue"
H1=$(height)
stop_node "$OUT_IDX"
ok "node $OUT_IDX stopped at height $H1 (the validator that left the set at the rotation)"
wait_height $((H1 + 5))
eq "$(comet_set "$((H1 + 4))" | jq -c 'length')" 4 "validators CometBFT holds at $((H1 + 4))"
COMMIT="$(curl -s "http://127.0.0.1:$(port "$RPCN" 1)/commit?height=$((H1 + 4))")"
SIGNED="$(jq -r '[.result.signed_header.commit.signatures[] | select(.block_id_flag == 2)] | length' <<<"$COMMIT")"
[ "$SIGNED" -ge 3 ] && ok "block $((H1 + 4)) signed by $SIGNED of the 4 seats" || fail "block $((H1 + 4)) signed by $SIGNED of the 4"

step "Stop a seated validator's node: x/slashing jails it, x/selection ejects it, blocks continue"
H2=$(height)
XS="$(comet_set "$H2")"
XP="$(jq -r --arg x "$X" '.[$x]' <<<"$XS")"; TOTAL="$(jq '[.[]] | add' <<<"$XS")"
[ $((3 * XP)) -lt "$TOTAL" ] && ok "the seat holds $XP of $TOTAL, below a third" || fail "the seat holds $XP of $TOTAL, not below a third"
stop_node "$X_IDX"
ok "node $X_IDX stopped at height $H2: $X"
HQ=0
for _ in $(seq 1 120); do
  HQ=$(height)
  [ "$(query_set "$HQ" | jq -r --arg x "$X" 'has($x)')" = false ] && break
  HQ=0; sleep 1
done
[ "$HQ" -gt 0 ] || fail "the seat of $X was not ejected within 120 s"
eq "$(Q staking validator "$X" | jq -r '(.validator // .) | .jailed')" true "x/staking jailed $X for downtime"
EJ=""
for h in $(seq "$H2" "$HQ"); do
  EJ="$EJ$(curl -s "http://127.0.0.1:$(port "$RPCN" 1)/block_results?height=$h" |
    jq -c --arg h "$h" --arg x "$X" '.result.finalize_block_events[]? | select(.type == "selection_seat_ejected")
      | ([.attributes[] | {(.key): .value}] | add) as $a | select($a.validator == $x) | {height: ($h | tonumber), reason: $a.reason}')"
done
printf 'ejection: %s
' "$EJ" >&2
eq "$(jq -rs '.[0].reason' <<<"$EJ")" jailed "ejection reason"
HE="$(jq -rs '.[0].height' <<<"$EJ")"
wait_height $((HE + 3))
eq "$(comet_set "$((HE + 1))" | jq -r --arg x "$X" 'has($x)')" true "CometBFT still holds $X at $((HE + 1))"
eq "$(comet_set "$((HE + 2))" | jq -r --arg x "$X" 'has($x)')" false "CometBFT drops $X at $((HE + 2)), two blocks after the ejection"
eq "$(comet_set "$((HE + 2))" | jq -S -c .)" "$(query_set "$HE" | jq -S -c .)" "CometBFT's set at $((HE + 2)) = the query's set after EndBlock $HE"
eq "$(Q selection active-set | jq -r .mode)" MODE_SELECTED "mode"
wait_height $((HE + 8))
COMMIT="$(curl -s "http://127.0.0.1:$(port "$RPCN" 1)/commit?height=$((HE + 7))")"
eq "$(jq -r '.result.signed_header.commit.signatures | length' <<<"$COMMIT")" 3 "validators in the commit of block $((HE + 7))"
SIGNED="$(jq -r '[.result.signed_header.commit.signatures[] | select(.block_id_flag == 2)] | length' <<<"$COMMIT")"
[ "$SIGNED" -ge 2 ] && ok "block $((HE + 7)) signed by $SIGNED of the 3" || fail "block $((HE + 7)) signed by $SIGNED of the 3"
ok "height $(height): the chain kept producing blocks through both faults"

step "Demo complete: stock set, a drawn round, a rotation written into CometBFT, blocks after, two faults survived"
