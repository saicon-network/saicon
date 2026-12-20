# Joining a SAICON network

> Operator reference for adding a node — and then a validator — to a running SAICON network such
> as the `saicon-devnet-1` DevNet. The step-by-step commands are in [RUN_A_NODE.md](RUN_A_NODE.md);
> this document gives the reasoning behind them, the validator's rules, the sentry layout and the
> troubleshooting table. SAICON is a standard Cosmos SDK v0.53.8 chain on CometBFT v0.38.25: their
> documentation, Cosmovisor, and the usual wallets and libraries apply unchanged.
>
> [`./scripts/rehearse-join.sh`](../scripts/rehearse-join.sh) rehearses the join of §1 to §4 on one
> machine, playing three separate operators: an empty node takes a genesis and a peer, syncs, gets
> tokens, registers a validator and turns `ACTIVE` once attested. Its nodes join a young local chain
> from genesis and catch up by replaying its blocks, so the state sync of §2 and the image's fast-node
> setting (RUN_A_NODE.md step 4) are not part of it. Run it yourself before you touch a real
> network (§9). The VRF steps of §5 are rehearsed by `./scripts/rehearse-upgrade-v0.10.0.sh` (after an
> in-place upgrade) and `./scripts/demo-randomness.sh` (a single node).
>
> Binary `saicond` · denom `nscn` (1 SCN = 100,000,000 nscn) · ports: P2P `26656`, RPC `26657`,
> REST `1317`, gRPC `9090`.

> **Which release a network runs decides which rules apply.** Read it first:
> `curl -s https://api.saicon.world/cosmos/base/tendermint/v1beta1/node_info | jq -r .application_version.version`.
> The DevNet runs **v0.11.0** under Cosmovisor, taken by a governance upgrade at height 630,000 on
> 28 November 2026 (v0.10.0 came the same way, at height 262,701). Every rule of §5 applies: the
> 2,000 SCN entry floor, the stake caps, the 60-day lock-up (longer on request), at most three
> validators per delegator, a 100 SCN minimum delegation, and activation only once the validator's
> entity is attested (§0). Join with the node image for that release,
> `ghcr.io/saicon-network/saicon:v0.11.1` (the state machine of v0.11.0; [RUN_A_NODE.md step 1](RUN_A_NODE.md#1-pull-the-image-of-the-release-the-network-runs)).

---

## 0. Who does what

Joining involves the operator and the network's attestor:

| The joining operator | The network's attestor |
|---|---|
| starts an empty node, gives it the network's genesis and a peer, waits for it to sync | — |
| creates a key and funds its account with at least **2,000 SCN** of its own, plus a little to spare | — |
| registers the validator (`create-validator`) and checks its status | attests the validator's entity, which turns it from `STATUS_BONDING` to `STATUS_ACTIVE` |

The stake is the operator's own: SCN are not handed out on request.

Joining and bonding need no one's permission: there is no allow-list for running a node or for
registering a validator. The one approval is the attestation (since v0.10.0): a validator that brings
at least 2,000 SCN of its own, within the network's caps (§5), becomes active when it bonds *and* an
attestor has attested the entity it belongs to. Until then it is bonded and signs blocks, but reads
`STATUS_BONDING` and earns nothing. The attestation can come before or after you create the
validator.

## 1. What you need from the network

Three things: the chain-id, a peer, and the genesis. The DevNet publishes all three in
[`chain/networks/saicon-devnet-1/`](../networks/saicon-devnet-1/) — `genesis.json`, its SHA-256 in
`genesis.json.sha256`, and `chain.json` (the network's entry in the Cosmos chain-registry format,
which wallets and explorers read: chain-id, peer, public endpoints, release binaries).

```bash
NET=https://raw.githubusercontent.com/saicon-network/saicon/main/chain/networks/saicon-devnet-1
RPC=https://rpc.saicon.world                       # the DevNet; any node's RPC works

curl -s $RPC/status | jq -r '.result.node_info.network'     # chain-id: saicon-devnet-1
curl -s $RPC/status | jq -r '.result.node_info.id'          # node id, for the peer address
curl -sO $NET/genesis.json && curl -sO $NET/genesis.json.sha256
sha256sum -c genesis.json.sha256                            # macOS: shasum -a 256 -c
```

`sha256sum -c` must print `genesis.json: OK`. The DevNet's genesis is
`6bb888ed3cc63498a812a967d09d456484e5959d1bae004262cd0a49c634dc61`; every operator who checks it
holds byte for byte the file the network started from. A file of any other checksum is a
different chain.

The peer address is `<node-id>@p2p.saicon.world:26656`, and `chain.json` lists it ready to use under
`peers.persistent_peers` (today `d6dd52e389f126b9323cd353fd65afed2d871aaf@p2p.saicon.world:26656`).
That peer is also the DevNet's one validator; moving it behind two sentries is planned for S11, and
the peer in `chain.json` changes with it. The genesis changes only when the DevNet restarts from a
fresh genesis. Read the published files rather than copying values from old notes.

**The genesis must be the network's.** `saicond init` writes a genesis of its own; a node started
with it is a different chain and stops at once with *"validator set is empty after InitGenesis"*.

## 2. Start a node and let it sync

**Join from a snapshot, not from block 1.** A node that starts from genesis would have to replay
every block with the release that produced it (v0.9.x up to height 262,700, v0.10.x up to 629,999,
v0.11.0 from 630,000), and no DevNet peer can hand it those blocks: the DevNet's node keeps only the
last 302,400 blocks, the evidence window of the validator profile. A new node therefore restores a
recent state-sync snapshot, which every DevNet node offers each 1,000 blocks, and follows the chain
from there. CometBFT checks the snapshot against a block hash you take from the network (the *trust
height* and *trust hash* below), so a peer cannot hand you a forged state.

**The node must run the release the network runs now.** It restores the state and then executes
the next block with its own binary, so an older binary cannot follow the chain; v0.11.0 today.
For the same reason `saicond genesis validate-genesis` refuses the published genesis, which predates
parameters added since: on v0.11.0 it stops at an error about a missing section or parameter, and
which one it names first varies from run to run. The checksum is the check that matters, and the
node starts from it.

### With Docker (the published image)

The commands are [RUN_A_NODE.md steps 1 to 6](RUN_A_NODE.md#join-the-devnet), and they are not
repeated here so the two cannot drift. What they rely on:

- **The image** is `ghcr.io/saicon-network/saicon:<release>`, built for `linux/amd64`. It runs as
  user `saicon` with its home at `/home/saicon/.saicon`, and has `jq` and `wget` but **not `curl`**,
  so every step that reads the network runs inside it.
- **Step 3** writes the genesis (checked against its SHA-256), `persistent_peers` from `chain.json`,
  and the `[statesync]` section into the volume: `enable = true`, the public RPC twice as
  `rpc_servers` (the light client wants two; the same one twice is accepted), a trust height 2,000
  blocks back with that block's hash, and a `trust_period` of 168 h, well inside the 21-day
  unbonding period.
- **Step 4** starts the image's entrypoint, `/usr/local/bin/entrypoint-singlenode.sh`. On a volume
  that already holds a genesis it skips initialisation, applies the `NODE_PROFILE` retention profile
  and the snapshot settings on every start, and runs `saicond` under Cosmovisor v1.7.3 with
  `--minimum-gas-prices 0nscn`. It passes no flags of yours to `saicond`: everything else goes into
  `config.toml` or `app.toml` in the volume, which is why step 3 writes the peer there.
- **The fast-node setting.** With `[statesync]` enabled in `config.toml`, the v0.11.1 entrypoint sets
  `iavl-disable-fastnode = true` in `app.toml` on every start and logs it, and never sets it back to
  false. A node restored from a DevNet snapshot has come up with IAVL's fast-node index missing the
  staking module's entries and halted on its first block (§8); reading the state tree directly
  avoids it. The v0.11.0 image and the binary path do not do this: set it by hand there.
  For new restores after the v0.12.0 upgrade, IAVL v1.2.8 needs no override. The v0.12.0
  entrypoint leaves existing settings untouched. Keep `true` on previously restored homes.
- **Cosmovisor's layout** is seeded once, from the image's binary. A state-synced home holds no
  `data/upgrade-info.json`, so the image's `saicond` becomes `cosmovisor/genesis`; at the next
  upgrade's height Cosmovisor backs up `data/`, downloads the release binary the plan names (its
  SHA-256 is required) and switches `cosmovisor/current` to it. From then on the image's own
  `saicond` is older than the one that runs: use `/home/saicon/.saicon/cosmovisor/current/bin/saicond`
  in `docker exec`. `COSMOVISOR=0` starts `saicond` directly.
- **Without the entrypoint** (`docker run … $IMG start --home … --minimum-gas-prices 0nscn`, the
  image's default entrypoint is `saicond` itself) the node runs no Cosmovisor and takes each upgrade
  by hand: at the upgrade height it stops with `UPGRADE "<name>" NEEDED`, and you start it again on
  the new release's image. The binary start below works the same way.

### From the binary

On Linux, amd64 or arm64. On macOS the `sed -i` commands need `sed -i ''` and `sha256sum -c` is
`shasum -a 256 -c`.

```bash
V=v0.11.0; ARCH=amd64                                   # or arm64
REL=https://github.com/saicon-network/saicon/releases/download/$V
curl -sLO $REL/saicond_${V}_linux_$ARCH && curl -sLO $REL/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS                # saicond_v0.11.0_linux_amd64: OK
chmod 755 saicond_${V}_linux_$ARCH && sudo mv saicond_${V}_linux_$ARCH /usr/local/bin/saicond
saicond version                                         # v0.11.0

RPC=https://rpc.saicon.world
NET=https://raw.githubusercontent.com/saicon-network/saicon/main/chain/networks/saicon-devnet-1
LATEST=$(curl -s $RPC/block | jq -r .result.block.header.height)
TRUST_HEIGHT=$((LATEST - 2000))
TRUST_HASH=$(curl -s "$RPC/block?height=$TRUST_HEIGHT" | jq -r .result.block_id.hash)
# a command that turns state sync on in config.toml; run inside the node's config directory
STATESYNC="sed -i -e '/^\[statesync\]/,/^\[/{s#^enable = .*#enable = true#;s#^rpc_servers = .*#rpc_servers = \"$RPC:443,$RPC:443\"#;s#^trust_height = .*#trust_height = $TRUST_HEIGHT#;s#^trust_hash = .*#trust_hash = \"$TRUST_HASH\"#;s#^trust_period = .*#trust_period = \"168h0m0s\"#}' config.toml"
PEERS=$(curl -s $NET/chain.json | jq -r '[.peers.persistent_peers[] | .id + "@" + .address] | join(",")')

saicond init my-node --chain-id saicon-devnet-1 --default-denom nscn --home ~/.saicon
(cd ~/.saicon/config && curl -sO $NET/genesis.json && curl -s $NET/genesis.json.sha256 | sha256sum -c \
  && sh -c "$STATESYNC" && case "$V" in v0.11.*) sed -i 's#^iavl-disable-fastnode = .*#iavl-disable-fastnode = true#' app.toml ;; esac)
saicond start --home ~/.saicon --minimum-gas-prices 0nscn --p2p.persistent_peers "$PEERS"
# after "Snapshot restored" and the first "executed block": stop it (Ctrl-C) and start it again
```

To take upgrades by themselves as the image does, run the binary under Cosmovisor v1.7.3 instead:
copy it to `~/.saicon/cosmovisor/genesis/bin/saicond`, set `DAEMON_NAME=saicond`,
`DAEMON_HOME=$HOME/.saicon`, `DAEMON_ALLOW_DOWNLOAD_BINARIES=true`,
`DAEMON_DOWNLOAD_MUST_HAVE_CHECKSUM=true` and `DAEMON_RESTART_AFTER_UPGRADE=true`, and start
`cosmovisor run start --home ~/.saicon --minimum-gas-prices 0nscn` with the same peer.

**Why the one restart.** Right after the snapshot is restored, the node asks its peers how far
the chain has got. With a single peer the answer can arrive late, and the node then decides it is
already at the top and follows new blocks one at a time instead of downloading the gap. Restarted
once, it downloads the gap at full speed: on the DevNet a node 1,000 blocks behind caught up in
under a minute. With Docker the restart is `docker restart $NAME` (RUN_A_NODE.md step 5). Restart
only after the first `executed block`: a node stopped between the restore
and its first block refuses to start again (*"state and store height mismatch"*), and has to be
reset (`saicond comet unsafe-reset-all --home …`) and synced again.

### Choose what the node keeps

Three profiles: `NODE_PROFILE=validator|full|archive` for the image's entrypoint (default
`validator`), flags on `start` for the binary, or the same keys in `config/app.toml`. They differ
only in how much history the node stores; every one follows the chain and can serve as a peer.

| Profile | Keeps | For | Flags to add to `start` |
|---|---|---|---|
| **validator** | the last 100,000 states and the blocks of the evidence window (302,400) | signing blocks | `--pruning custom --pruning-keep-recent 100000 --pruning-interval 10 --min-retain-blocks 302400` |
| **full** | every block, the last 100,000 states | RPC and queries for recent state, an explorer's block and transaction pages | `--pruning custom --pruning-keep-recent 100000 --pruning-interval 10 --min-retain-blocks 0` |
| **archive** | everything | historical queries at any height, audits | `--pruning nothing --min-retain-blocks 0` |

Add `--state-sync.snapshot-interval 1000 --state-sync.snapshot-keep-recent 2` to any of them so
the node offers state-sync snapshots: a later operator can then join from a recent snapshot
instead of replaying the chain. The validator profile cannot drop blocks inside the evidence
window whatever `--min-retain-blocks` says: the node keeps what consensus safety needs first.
The entrypoint applies the profile and the snapshot settings on every start, so changing
`NODE_PROFILE` and starting the container again is enough. Whatever the profile, a node that joins
by state sync holds history from its snapshot height on: an archive started this way keeps every
block and state from that height.

### Check it has synced

With Docker, [RUN_A_NODE.md step 6](RUN_A_NODE.md#6-check-it-has-caught-up). With the binary:

```bash
saicond status | jq '.sync_info | {height: .latest_block_height, catching_up}'
```

Done when `catching_up` is `false` and the height keeps climbing. A node that is not a validator
stops here: it follows the chain, serves queries, and adds a peer to the network.

## 3. Create a key and check the balance

```bash
docker exec -it $NAME saicond keys add operator --home $H      # RUN_A_NODE.md step 8
```

Inside the container the key is stored in the node home on the volume, encrypted with a passphrase
you choose here, and every later `keys` or `tx` command asks for it again — so run them with
`docker exec -it`. From here on, the commands are written for the binary; in Docker prefix them
with `docker exec -it $NAME` and add `--home $H` (the variables of RUN_A_NODE.md step 2).

The command prints a 24-word **mnemonic**. Write it down on paper, offline, and never paste it into
a chat, an issue or a file — it is the only way back to the key.

Before bonding, check that your account has at least 2,000 SCN available for the self-bond.
Keep a buffer for other transactions.

```bash
saicond q bank balances <your-address>
```

## 4. Become a validator

Write the validator description. The `pubkey` is your node's consensus key (with Docker,
[RUN_A_NODE.md step 10](RUN_A_NODE.md#10-register-the-validator) writes the whole file inside the
container):

```bash
saicond comet show-validator --home ~/.saicon
```

```json
{
  "pubkey": <the output above>,
  "amount": "200000000000nscn",
  "moniker": "my-node",
  "commission-rate": "0.05",
  "commission-max-rate": "0.20",
  "commission-max-change-rate": "0.01",
  "min-self-delegation": "1"
}
```

`amount` is your own stake — at least `200000000000nscn` (2,000 SCN). Then:

```bash
saicond tx staking create-validator validator.json --from operator \
  --chain-id saicon-devnet-1 --fees 0nscn --gas 600000
saicond q tx <txhash>                                       # code 0
saicond q validatorregistry validator <your-saiconvaloper…>  # STATUS_BONDING until attested, then STATUS_ACTIVE
```

`create-validator` with the 2,000 SCN self-bond uses **203,389 gas** (measured on v0.10.0 in the app
test harness; 197,780 on v0.9.1), so the 200,000 default runs out (`out of gas in location:
ReadFlat`). Send `--gas 600000`, as above and as the rehearsal scripts do, or `--gas auto
--gas-adjustment 1.5`. Fees are 0 on the DevNet, so the limit costs nothing.

Your validator address is `saicond keys show operator --bech val -a`. The validator moves to
`STATUS_ACTIVE`, with `compliance_flag: true`, at the end of the block in which its entity is
attested (§5); read where it stands with `saicond q entityregistry validator-entity <saiconvaloper…>`
(`{}` before the attestation; then `attested`, `entity_id`, and `pending` while it waits for a seat).
It starts earning once it is in the bonded set, `ACTIVE`, and has Empirical Points, which accrue over closed epochs — the reward gate is `ACTIVE ∧ C=1 ∧ EP>0`
([DEVELOPMENT.md](DEVELOPMENT.md) §2.5). From v0.12.0 a validator also has to be in the
consensus set to receive its equal PoP share. Check `saicond q selection active-set`.
Transaction fees are allocated separately by the actual power in each commit.

## 5. The rules your validator meets

| Rule | Value | What you see if you break it |
|---|---|---|
| Own stake to enter | ≥ 2,000 SCN, from your own account — delegations never count | `self-bond below the entry floor` (code 1103) |
| Room under the global cap | your stake ≤ the network's headroom | `global bonded cap reached` (code 1101) |
| Room under the per-validator cap | your stake ≤ the validator cap | `validator cap reached` (code 1102) |
| Lock-up | up to v0.11.x: your own stake cannot be withdrawn for **60 days** after you bond; leaving after that takes the 21-day unbonding period | `validator self-stake is locked` (code 1104) |
| Lock-up *(v0.12.0)* | **none** unless you commit to one at registration; a lock recorded before v0.12.0 runs to its recorded expiry, and an exit can be requested only after it | `validator self-stake is locked` (code 1104), with the unlock time |
| Longer lock-up *(v0.9.1)* | `register-validator` may commit to more than 60 days, up to **10 years** (315,360,000 s); from v0.12.0 any positive value up to that is a voluntary lock, and 0 is none | `requested self-stake lock-up is longer than the chain maximum` (code 1106) |
| Leaving | up to v0.11.x: withdraw **all** of your own stake, or keep at least 2,000 SCN — nothing in between | `remaining self-bond would fall below the entry floor` (code 1104) |
| Leaving *(v0.12.0)* | `saicond tx validatorregistry request-exit` once your stake is not locked. Unless deferred by the exit limits, the exit takes effect in the first block after the next participation-epoch boundary (T0): all of your own stake is undelegated there, the validator signs T0 and T0 + 1 for the last time and no block from T0 + 2 on, and the epoch closing at the boundary is still paid. A withdrawal that would leave less than 2,000 SCN is refused outside an exit, and every own-stake withdrawal while one is pending. See pending exits with `saicond q validatorregistry pending-exits` | `validator exit is not possible` (code 1109) · `validator exit is pending` (code 1108) |
| Own stake after an exit *(v0.12.0)* | comes back in one piece **50 days after T0**, not after the 21-day unbonding; your delegators keep the 21-day unbonding. Until it is back, cancelling that unbonding and unjailing the validator are refused. The return time and whether the stake is back are on the validator's record (`exit.stake_return_time`, `exit.stake_returned`) and in `saicond q validatorregistry held-exits` | `validator exit has taken effect` (code 1110) |
| Attested entity *(v0.10.0)* | your validator is a member of an entity that an attestor has attested; no more than **2** of an entity's validators hold `ACTIVE` seats | the validator stays `STATUS_BONDING` (bonded in consensus, no score, no rewards) until attested or until a seat frees |
| Entity stake cap *(v0.10.0)* | the entity's validators together take at most 5% of the base the validator cap uses (floored by `entity_cap_floor`) | `entity aggregate stake cap reached` (code 1114); `validator takes no new stake while its entity standing is frozen` (code 1115) |
| Gas *(v0.10.0)* | `create-validator` uses 203,389 and a delegation into an 8-member entity 202,600, both over the 200,000 default — send `--gas 600000` or `--gas auto --gas-adjustment 1.5` | `out of gas in location: ReadFlat` |
| Fees | `--fees 0nscn` on the DevNet | — |
| Validators per delegator *(v0.9.0)* | an account delegates to at most **3** validators; your own validator does not count | `delegator already holds the maximum number of validators` (code 1112) |
| Minimum delegation *(v0.9.0)* | 100 SCN per delegation | `delegation below the minimum` (code 1113) |
| Commission *(v0.12.0)* | your rate lies between the floor, **5%** (`min_commission_rate`), and the ceiling, **20%** (`max_commission_rate`), both set by governance; `commission-max-rate` is at most the ceiling too. `saicond q stakeengine commission-bounds` shows both | `cannot set validator commission to less than minimum rate of 0.050000000000000000` (x/staking; on `edit-validator`, `commission rate cannot be less than the min commission rate`); `commission rate 0.250000000000000000 is above the commission ceiling 0.200000000000000000` (code 1116); `commission max rate 0.250000000000000000 is above the commission ceiling 0.200000000000000000` (code 1117) |

A version in brackets is the release that brought the rule. The DevNet runs v0.11.x: every rule in
the table is in force there except the v0.12.0 rows, which replace the plain Lock-up and Leaving rows
and add the commission bounds when the network takes the `v0.12.0` upgrade; until then the DevNet
runs with a 0% commission floor and no ceiling. At the upgrade a validator outside the bounds is
moved inside them (its rate into the range, its max rate down to the ceiling), and a later
governance change that narrows them does the same. A validator can never change its own max rate
(x/staking allows no edit of it), so a max rate lowered by the upgrade or by a later cut of the
ceiling stays lowered even if the ceiling is raised again; a floor raise can move a max rate up to
the new rate, and a max change rate shrinks when it exceeded the new max rate. Codes 1101–1104 (the
caps and the floor) and 1112–1117 come from `x/stakeengine`; the lock-up's 1104 and 1106, and the
exit's 1108–1110, from `x/validatorregistry`.

The current caps and headroom:

```bash
curl -s https://api.saicon.world/saicon/chain/stakeengine/v1/caps | jq
```

A lock recorded before v0.12.0 runs to expiry. After the upgrade, new validators choose
whether to lock their own stake. To leave, check `saicond q validatorregistry pending-exits`
after filing the request and `saicond q validatorregistry held-exits` after it takes effect.

### The VRF key and the shadow draw *(v0.10.0)*

From v0.10.0 the chain runs per-validator VRF randomness in **shadow mode** (`x/randomness`): each
round, the entities in the pool submit a VRF output, the chain verifies it, chains a seed and
publishes a draw of 22 entities (or the whole pool, if smaller). The published entity draw stays separate from seat
selection. From v0.12.0, `x/selection` uses the round seed for its own lottery. If submissions
fall short of quorum, the chain skips the draw and keeps the existing set subject to ejections.
Check `saicond q selection latest-rotation` after the upgrade. To participate in the randomness
round, your validator must already be a member of an attested entity.

1. **Make a key.** It is a separate VRF key, neither the consensus key nor the operator key.
   ```bash
   saicond vrf keygen --output ~/.saicon/config/vrf_key.json      # mode 0600, refuses to overwrite
   saicond vrf show --vrf-key-file ~/.saicon/config/vrf_key.json   # the 64-hex public key
   ```
   Back the file up like `priv_validator_key.json` and keep it out of git and chats. It is needed
   online once per rotation. **Never delete or regenerate it on a live network**: the chain keeps your
   old public key bound to your validator for good, so a new key means a new offer.
2. **Offer it.** The operator account signs; the proof of possession is made locally over the chain id
   and your validator address:
   ```bash
   saicond tx entityregistry offer-vrf-key --vrf-key-file ~/.saicon/config/vrf_key.json \
     --from operator --chain-id saicon-devnet-1 --fees 0nscn --gas auto
   ```
3. **Have it bound.** The attestor lists the key in the attestation of your entity (the same id, name,
   hash and validators, plus `--vrf-keys '{"validator":"saiconvaloper1…","vrf_public_key":"<64 hex>"}'`).
   The attestor can only bind a key you have offered. Check:
   `saicond q entityregistry vrf-key <saiconvaloper…>` shows the bound key and the height it was bound at.
4. **Run the submitter.** `./scripts/vrf-submit-loop.sh` (in the image as `/usr/local/bin/vrf-submit-loop.sh`)
   runs `saicond tx randomness submit-vrf` every 30 seconds and sends one transaction per round. Set
   `CHAIN_ID`; `SAICON_HOME`, `FROM`, `KEYRING`, `NODE`, `INTERVAL` and `FEES` have defaults. It must run
   durably, so that a container restart does not stop it.

What to expect:

- **A round is a rotation: `rotation_epochs` (7) participation epochs.** On the DevNet's 100-block
  epoch that is 700 blocks, with a 100-block window before each; "weekly" holds only at the production
  epoch. `saicond q randomness round` shows the current round, its window heights, its pool and the
  submissions so far; `saicond q randomness latest-draw` shows the last closed round.
- **A new key counts one to two rounds after it is bound** (it counts in round N only if it was bound
  before round N-1's window opened), and round 1 after the upgrade counts no key at all. Until then
  `submit-vrf` prints `not designated this round` and exits 0.
- **One validator per entity submits.** The entity's designated submitter is its ACTIVE member with the
  lowest operator address among those holding a counted key. The others print `not designated`.
- **Clients submit from the second block of the window.** The pool is snapshotted at the end of the
  block just before the window, and submissions are accepted from the window's first block, O. A
  transaction is simulated against the last committed block, so with `--gas auto` at latest height
  O-1 the simulation is refused; the first attempt that works is made once block O is the latest,
  and the transaction lands in O+1. The loop logs `submit-vrf failed` (the refusal says "the window
  opens at height O") and retries, so nothing needs doing. A proof that reaches a block at or after the rotation height is refused
  as late, and the round does not wait for it.
- **Gas** (measured): `offer-vrf-key` 60,671, `submit-vrf` 53,172, an attestation with one key 71,477
  and with eight keys 165,833; all under the 200,000 default.

What the draw does and does not tell you: it leaves a bounded residual and is not a guarantee. An entity that
submits last can see the others' outputs and choose between submitting and withholding; cooperating
entities multiply that choice; and the proposer of a window block can leave submissions out. The
VRF removes grinding; it does not claim that the draw cannot be influenced. On a network with one
validator the quorum of 2/3 of one is one, and the single output is all the entropy there is, so such a
network exercises the machinery and shows nothing about manipulation.
The residual is described in [ADR-0008](adr/ADR-0008-voting-power-and-selection.md) and
DEVELOPMENT.md §1.4. The key ceremony is rehearsed by `./scripts/demo-randomness.sh` (a native
single node) and, after an in-place upgrade, by `./scripts/rehearse-upgrade-v0.10.0.sh`; the
join rehearsal of §9 does not exercise it.

## 6. Why one more validator rarely makes the network safer

Consensus needs **more than two thirds of the voting power** online, and voting power is stake.
Counting nodes says nothing; counting stake does.

The rehearsal shows it plainly: node A holds 1,000,000 SCN, B 10,000, C 2,000. Stop B and blocks
keep coming. Stop A and the chain stops — B and C together hold about 1% of the power.

| Validators, equal stake | Can be offline without a halt |
|---|---|
| 1 | none |
| 2 | none — each holds 1/2, the other alone is below 2/3 |
| 3 | none — two of three hold exactly 2/3, which is not *more* than 2/3 |
| **4** | **one** |
| 7 | two |

The chain itself runs with any number of validators, a single one included — nothing in it
requires three, or four. The table is only about outages. So a network that has to survive one
of its own validators going down needs **at least four
validators of roughly equal stake** — not three. Joining validators with the 2,000 SCN minimum add
participation, not fault tolerance, until their stake is comparable.

## 7. Networking and keys

- **Inbound 26656** is what other nodes dial. A node that only syncs needs outbound 26656. A
  full node or sentry that wants to be dialled announces itself: set
  `external_address = "<public-ip-or-dns>:26656"` under `[p2p]` in `config/config.toml` (edit the
  file, or `saicond config set config p2p.external_address "<ip>:26656" -s`; without `-s` the
  command refuses CometBFT keys with *cometbft config is not supported*). **This does not apply to
  a validator behind sentries**: it leaves `external_address` empty and is never announced (see
  the sentry guide below). A validator that runs alone, without sentries, accepts inbound 26656
  and may announce itself.
- **Keep RPC 26657, REST 1317 and gRPC 9090 closed to the public** on a validator. Bind them to
  localhost and reach them over SSH.
- **Keep the host clock in sync with NTP** (`timedatectl status`: `System clock synchronized: yes`;
  chrony or systemd-timesyncd). From v0.10.0 the node's CometBFT (v0.38.25) rejects any block whose
  time is **60 s or more ahead** of the node's own clock (`block_time_tolerance` in `config.toml`), so
  a node whose clock runs behind the network refuses blocks the others accept. Containers share the
  host clock; never step it while the node runs.
- **Back up two files**: the mnemonic (§3) and `config/priv_validator_key.json`, the consensus
  key. Keep neither in git or a chat.
- **Never run the same `priv_validator_key.json` on two machines at once.** Two copies sign
  conflicting blocks: that is a double-sign — 10% of the validator's stake slashed on the DevNet
  (`saicond q slashing params`), jail, and a permanent tombstone on the key.
- The examples use the default keyring, which encrypts the key with your passphrase.
  `--keyring-backend test` (used by the rehearsal) keeps keys unencrypted on disk — fine for a
  rehearsal, never for real funds.

### Run the validator behind sentries

A validator's job is to sign. Anyone who learns its address can flood it, so the expected layout
([ADR-0015](adr/ADR-0015-sentry-layout-and-node-exposure.md), sizing in
[node-requirements.md](node-requirements.md)) puts **two sentries** between it and the network: ordinary
`full` nodes that take the peer traffic and carry the validator as a *private peer* — dialled, never
advertised. Two, because with one the validator is cut off whenever that sentry is down, and a
validator without peers stops signing. Three machines for one seat; put the sentries at different
providers if you can. It is expected rather than required on the DevNet.

```
 network ◄── p2p 26656 ──► sentry A ─┐
                                      ├── p2p 26656, private ──► validator (signs; no public ports)
 network ◄── p2p 26656 ──► sentry B ─┘
```

**The rule that makes the layout work: the validator never connects to a node that gossips, and
never announces itself.** A node that dials another node tells it its own `external_address` (its
listen address if that is empty); a node with `pex` on stores that address and passes it on. So the
validator dials **only its own two sentries** (which hold it as a private peer), keeps
`external_address` **empty**, and never goes through the §2 start with the public DevNet peer. Its
state sync downloads over HTTP RPC (light client) and from its sentries; HTTP does not carry the
p2p address.

**An existing validator** that already joined through §2 to §5 with `pex` on has announced its
address to the DevNet's nodes; moving it behind sentries stops further gossip but cannot recall that.
If hiding matters, give the validator a new IP address (the consensus key `priv_validator_key.json`
stays; only the address changes).

**1. Start the two sentries first.** Each is a node from §2 on the `full` profile with
state-sync snapshots on — with Docker, [RUN_A_NODE.md steps 1–6](RUN_A_NODE.md#join-the-devnet)
with `NODE_PROFILE=full` (the entrypoint turns snapshots on); with the binary, the full profile's
flags plus `--state-sync.snapshot-interval 1000 --state-sync.snapshot-keep-recent 2`. The join
applies to each one unchanged: genesis checked against its checksum, state sync, the one restart. A sentry holds **no validator or operator key**: `init` gives it a
throw-away `priv_validator_key.json`, which is never bonded. Open inbound `26656` to the world; keep
`26657`, `1317` and `9090` closed to the public, with RPC on `127.0.0.1` (the §2 steps already
leave it there). **A sentry never serves public RPC**: `/net_info` and `/dump_consensus_state` are
ordinary routes, not unsafe ones, and they list every peer's id and address, the validator's included.
Public RPC and REST go on a separate full node that peers with the sentries and never with the
validator.

**2. Read the node ids** (a node id identifies the machine's `node_key.json`; it is public and is not
a signing key). Do this on the validator before the sentries are configured, and on each sentry:

```bash
# Docker: from the node's volume ($NAME, $H and $IMG as in RUN_A_NODE.md steps 1–2)
docker run --rm -v $NAME:$H $IMG comet show-node-id --home $H
# binary
saicond comet show-node-id --home ~/.saicon
```

Call them `SENTRY_A_ID`, `SENTRY_B_ID` and `VALIDATOR_ID`; the machines' addresses `SENTRY_A_IP`,
`SENTRY_B_IP` (public) and `VALIDATOR_PRIVATE_IP`: the private address at which the sentries reach
the validator. The three machines therefore share a private network (the provider's private network
or VPC, or a WireGuard tunnel); the validator has no public address for p2p.

**3. Configure each sentry**, then restart it. Four keys in `[p2p]` of `config/config.toml`: `pex`
on, the validator private (kept out of what the sentry gossips) and unconditional (always accepted),
and `addr_book_strict` off so a private validator address is accepted. `private_peer_ids` and
`unconditional_peer_ids` take **bare ids**: an entry written `id@host` is silently ignored, and a
sentry ignoring `private_peer_ids` advertises exactly the address it exists to hide. The keys are
edited with `sed` because that changes nothing else in the file; this helper works for both setups
(on macOS use `sed -i ''`):

```bash
setkey() { sed -i "s#^$1 = .*#$2#" "$CFG"; }     # setkey <key> '<key> = <value>'

# binary
CFG=~/.saicon/config/config.toml
setkey pex                    'pex = true'
setkey private_peer_ids       'private_peer_ids = "VALIDATOR_ID"'
setkey unconditional_peer_ids 'unconditional_peer_ids = "VALIDATOR_ID"'
setkey addr_book_strict       'addr_book_strict = false'

# Docker: the same four edits in the running sentry, plus the validator appended to the
# persistent peer that step 3 wrote; then restart it
docker exec $NAME sh -c 'cd /home/saicon/.saicon/config && sed -i \
  -e "s#^pex = .*#pex = true#" \
  -e "s#^private_peer_ids = .*#private_peer_ids = \"VALIDATOR_ID\"#" \
  -e "s#^unconditional_peer_ids = .*#unconditional_peer_ids = \"VALIDATOR_ID\"#" \
  -e "s#^addr_book_strict = .*#addr_book_strict = false#" \
  -e "s#^persistent_peers = \"\(.*\)\"#persistent_peers = \"\1,VALIDATOR_ID@VALIDATOR_PRIVATE_IP:26656\"#" config.toml
grep -E "^(pex|private_peer_ids|unconditional_peer_ids|addr_book_strict|persistent_peers) " config.toml'
docker restart $NAME
```

With the binary, start the sentry with the validator next to the DevNet peer as persistent peers,
and the full profile's flags (§2) plus snapshots:

```bash
saicond start --home ~/.saicon --minimum-gas-prices 0nscn \
  --pruning custom --pruning-keep-recent 100000 --pruning-interval 10 --min-retain-blocks 0 \
  --state-sync.snapshot-interval 1000 --state-sync.snapshot-keep-recent 2 \
  --p2p.persistent_peers "$PEERS,VALIDATOR_ID@VALIDATOR_PRIVATE_IP:26656"     # PEERS as in §2
```

**4. Start the validator, once both sentries are synced.** It is a node from §2 on the `validator`
profile, with three differences. `pex = false`; `external_address` stays empty (leave the key as
`init` wrote it); `persistent_peers` is exactly its two sentries, never the DevNet peer; and RPC
listens on loopback only. State sync uses the public RPC over HTTPS for the trust height and hash
(`$STATESYNC` of §2, unchanged) — or a sentry's RPC, if you bind that to a private interface the
validator reaches, by setting `RPC` to it before computing `$STATESYNC`. Either is HTTP; neither
announces the validator's p2p address. The snapshot itself comes from the sentries, which offer one
every 1,000 blocks once synced.

```bash
# binary: genesis and state sync as in §2, then
CFG=~/.saicon/config/config.toml
setkey pex               'pex = false'
setkey addr_book_strict  'addr_book_strict = false'
setkey external_address  'external_address = ""'
saicond start --home ~/.saicon --minimum-gas-prices 0nscn \
  --pruning custom --pruning-keep-recent 100000 --pruning-interval 10 --min-retain-blocks 302400 \
  --rpc.laddr tcp://127.0.0.1:26657 \
  --p2p.persistent_peers "SENTRY_A_ID@SENTRY_A_IP:26656,SENTRY_B_ID@SENTRY_B_IP:26656"

# Docker: RUN_A_NODE.md steps 1-3, then these edits on the volume BEFORE the first start, so the
# validator never dials the public peer step 3 wrote; then step 4 on the validator profile, with
# 26656 published on the private address only. RPC stays on 127.0.0.1, as init writes it.
docker run --rm -v $NAME:$H --entrypoint sh $IMG -c 'cd /home/saicon/.saicon/config && sed -i \
  -e "s#^pex = .*#pex = false#" \
  -e "s#^addr_book_strict = .*#addr_book_strict = false#" \
  -e "s#^external_address = .*#external_address = \"\"#" \
  -e "s#^persistent_peers = .*#persistent_peers = \"SENTRY_A_ID@SENTRY_A_IP:26656,SENTRY_B_ID@SENTRY_B_IP:26656\"#" config.toml
grep -E "^(laddr|pex|addr_book_strict|external_address|persistent_peers) " config.toml'
docker run -d --name $NAME --restart unless-stopped -v $NAME:$H -p VALIDATOR_PRIVATE_IP:26656:26656 \
  -e NODE_PROFILE=validator --entrypoint /usr/local/bin/entrypoint-singlenode.sh $IMG
```

The validator has no public RPC or REST (leave `[api] enable = false` in `app.toml`). Its firewall
admits `26656` **only from the two sentries' addresses**. Its own steps (§3 to §5: key, tokens,
`create-validator`) are the ones above, run on the validator. `addr_book_strict = false` is for
machines that see each other on private (RFC 1918) addresses, as CometBFT's sentry guidance notes;
the local rehearsal below runs on the default `true`.

**Docker and the host firewall.** Docker publishes a port through its own iptables rules, which are
evaluated before the rules `ufw` manages, so a `ufw` rule does not restrict a published port. Restrict
it at the provider's firewall (security group), publish on the private address as above, or add the
rule in the `DOCKER-USER` chain, which Docker consults first.

**5. Check it worked.** The commands below run as written for Docker (`docker exec` into the node: the
image has `wget` and `jq` but no `curl`) and, for the binary, with `curl` on the machine itself.

```bash
# --- on a sentry: the validator is among its peers
docker exec $NAME sh -c 'wget -qO- http://127.0.0.1:26657/net_info | jq -r ".result.peers[].node_info.id"'
curl -s localhost:26657/net_info | jq -r '.result.peers[].node_info.id'                   # binary
#   -> lists VALIDATOR_ID (and the peers the sentry found)

# --- on the validator: only its two sentries (RPC is loopback, so on the machine itself)
docker exec $NAME sh -c 'wget -qO- http://127.0.0.1:26657/net_info | jq -r ".result.n_peers, (.result.peers[].node_info.id)"'
curl -s 127.0.0.1:26657/net_info | jq -r '.result.n_peers, (.result.peers[].node_info.id)'  # binary
#   -> 2, SENTRY_A_ID, SENTRY_B_ID and nothing else

# --- on each sentry: its address book must not contain the validator
docker exec $NAME sh -c "jq '.addrs | length' $H/config/addrbook.json; grep -c VALIDATOR_ID $H/config/addrbook.json"
jq '.addrs | length' ~/.saicon/config/addrbook.json; grep -c VALIDATOR_ID ~/.saicon/config/addrbook.json   # binary
#   -> the first number is how many addresses the book holds, the second must be 0
#      (grep exits 1 when its count is 0; that is the expected answer here)
```

The address book is what a node gossips from: CometBFT refuses to store a private peer in it, so a
`0` there means the validator is not being passed on. The file is written every two minutes and on
shutdown, and a sentry that has just started holds few entries, so read the first number as well: a
second number of `0` means little when the book is empty; check again after the sentry has been up
for an hour. Then confirm the validator still signs (`saicond q slashing signing-info …`, §5)
before you stop watching it.

The repository ships the same layout as a runnable rehearsal on one machine, which checks every
point above except the address book (its nodes find each other through persistent peers, so their
books stay empty):

```bash
docker compose -f chain/docker-compose.testnet.yml -f chain/docker-compose.testnet.sentry.yml up -d
bash chain/scripts/test-sentry-layout.sh          # 22 checks: pex, private ids, no gossip, still signing
docker compose -f chain/docker-compose.testnet.yml -f chain/docker-compose.testnet.sentry.yml down -v
```

## 8. Troubleshooting

| Symptom | Cause, and the fix |
|---|---|
| `validator set is empty after InitGenesis` at start | the genesis is the one `init` wrote, not the network's. Replace it (§1), then reset the data from the failed start (next row) |
| the same error **after** replacing the genesis | the failed first start left state in `data/`. `saicond comet unsafe-reset-all --home …` clears it (keeps your keys), then start again |
| `set min gas price in app.toml or flag or env variable` | start with `--minimum-gas-prices 0nscn` |
| `BeginBlocker failed error="validator does not exist"`, then `CONSENSUS FAILURE!!!`, on the first block after a state-sync restore *(on the v0.11.0 image, or the binary)* | the restored node's fast-node index lacks the staking module's entries (`saicond q staking params` shows `unbonding_time: 0s`), while the state and its app hash are correct. Set `iavl-disable-fastnode = true` in `app.toml` and start the node again: it executes the block and goes on ([RUN_A_NODE.md, common issues](RUN_A_NODE.md#common-issues), for Docker). The v0.11.1 image sets it itself when state sync is on. Seen on two of three restores of the DevNet's 634,000 snapshot on 28 November 2026 (UTC); the v0.12.0 candidate uses cosmos/iavl v1.2.8 for new restores |
| `sh: curl: not found` inside the container | the image has no `curl`; use `saicond status`, or `wget -qO-` |
| `no matching manifest for linux/arm64/v8` on `docker pull` | the image is built for `linux/amd64`: `export DOCKER_DEFAULT_PLATFORM=linux/amd64` to run it under emulation, or use the `linux_arm64` release binary (§2) |
| `UPGRADE "<name>" NEEDED` and the node stops | a node started without Cosmovisor (`saicond start`, or the image without its entrypoint) reached an upgrade height: start it again on the release the upgrade names, or run it under Cosmovisor (§2) |
| `n_peers = 0`, never syncs | wrong peer address — re-read the peer from `chain.json` (§1); outbound 26656 blocked; clock skew |
| `catching_up` stays `true` | not actually peered, or the peer itself is stuck |
| a transfer "succeeded" but nothing arrived | the broadcast's `code: 0` is not the result — `saicond q tx <hash>` shows what happened (§3) |
| `account … not found` when querying a new address | it has never received anything yet — the funding has not landed |
| validator stays `STATUS_BONDING` after it bonded *(v0.10.0)* | its entity is not attested yet, or the entity already holds two active seats. `saicond q entityregistry validator-entity <saiconvaloper…>` shows `pending`; the attestor attests it, and it becomes active at the end of that block |
| `out of gas in location: ReadFlat` on `create-validator` *(v0.10.0)* | the default 200,000 gas is not enough (it uses 203,389) — `--gas 600000` or `--gas auto --gas-adjustment 1.5` |
| `window closed: round N is not accepting submissions` from `submit-vrf` *(v0.10.0)* | the window is not open, or has closed. Normal between rounds. The refusal in the block before a window opens is logged by the loop as `submit-vrf failed` and retried (§5, VRF key) |
| `not designated this round` from `submit-vrf` *(v0.10.0)* | no key of yours counts in this round, or another member of your entity is the designated submitter. A new key counts one to two rounds after it is bound; `saicond q randomness round` lists the pool and who is designated |
| `the key file is not the key bound for this round` *(v0.10.0)* | `vrf_key.json` holds a different key from the one bound for your validator. Use the file made for the bound key; a new key needs a new offer and a re-attestation |
| `has not offered this key` on an attestation *(v0.10.0)* | the operator has not sent `offer-vrf-key` with this exact key; the attestor cannot bind it first |
| the PoP reward does not show in the operator's balance *(v0.11.0)* | it is paid through `x/distribution`: commission to the operator, the rest to the delegators, the self-delegation included. `saicond q distribution commission <saiconvaloper…>` and `saicond q distribution rewards <saicon1…>` show it; `saicond tx distribution withdraw-rewards <saiconvaloper…> --commission --from operator --chain-id saicon-devnet-1 --fees 0nscn` collects both (the Docker form is in [RUN_A_NODE.md](RUN_A_NODE.md#10-register-the-validator)) |
| validator active but earns nothing | rewards go only to validators in the bonded set (the top `max_validators` by stake), `ACTIVE`, compliant and with Empirical Points. EP accrue over closed epochs: `saicond q participation ep <saiconvaloper…>`. Compliance is `saicond q compliance compliance <saiconvaloper…>` — no record counts as compliant |

## 9. Rehearse it locally

```bash
docker compose -f chain/docker-compose.yml build                        # builds saicond:dev
bash chain/scripts/rehearse-join.sh                                     # ~2 minutes
IMAGE=ghcr.io/saicon-network/saicon:v0.11.1 bash chain/scripts/rehearse-join.sh   # the release image
```

On an ARM64 machine, `export DOCKER_DEFAULT_PLATFORM=linux/amd64` before the release-image run.

It starts node A as the DevNet's genesis node, then has B and C each join from an empty node:
genesis from A's RPC, a peer, sync, a key, tokens from someone who has them (B is funded by A, C by
B), a refused 1,000 SCN validator, then two real ones that turn `ACTIVE`. Finally it stops B and
then A to show which outage halts the chain. Everything runs in its own Docker network with no
host ports, and is removed at the end (`KEEP=1` keeps it for poking around). Its nodes join a chain
a few blocks old, from genesis; a DevNet node joins by the state sync of §2.

## 10. Getting help

Open an issue at <https://github.com/saicon-network/saicon/issues/new/choose> and pick **Node operator question** (running a node, syncing, peers, staking, sentries) or
**Bug report**. The form asks for the `saicond version`, your profile, whether it runs in Docker or as a binary, the chain id, what you
expected, what happened and the relevant log lines. **Never paste a mnemonic, `priv_validator_key.json`
or `node_key.json`** — node ids, addresses and transaction hashes are fine. The forms cover running
a node and bugs; requests for SCN or for an attestation are not handled there.
