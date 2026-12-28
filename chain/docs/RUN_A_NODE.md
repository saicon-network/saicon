# Run a SAICON node

New to this? The [quick start](QUICKSTART.md) gets a node running in three blocks; this guide explains each step.

SAICON is a standard **Cosmos SDK** chain: Cosmos SDK v0.53.8 on **CometBFT** v0.38.25, binary
`saicond`, base denom `nscn` (1 SCN = 100,000,000 nscn), bech32 prefix `saicon`. Cosmovisor, the
Cosmos SDK and CometBFT documentation, Keplr and Leap, and the usual Cosmos libraries all apply
unchanged; this guide names what SAICON adds where it matters.

The network you join is the **DevNet**, chain-id `saicon-devnet-1`. It has run **v0.13.0** since
29 December 2026. Already running a node on v0.12.0?
[Take the v0.13.0 upgrade](#take-the-v0130-upgrade).

## Pick your path

| You want to | Path | Do |
|---|---|---|
| follow the DevNet, query it, or give it another peer | **Full node** | [steps 1–6](#join-the-devnet) |
| validate on the DevNet | **Validator** | [steps 1–6](#join-the-devnet) with `NODE_PROFILE=validator`, then [steps 7–10](#become-a-validator) |
| keep every block and every state from the moment your node joins | **Archive** | [steps 1–6](#join-the-devnet) with `NODE_PROFILE=archive` |
| try the chain on your own machine, shared with nobody | **Local network** | [one node or three validators](#run-a-local-network) |
| change the code | **From source** | [build from source](#build-from-source) |

This guide is the short form. The reasoning behind each step, the validator's rules, the sentry
layout and the troubleshooting table are in [MULTINODE-JOIN.md](MULTINODE-JOIN.md).

## Before you start

- **Docker.** The DevNet steps need nothing else: every step that needs `wget` or `jq` runs them
  inside the node image. The checks of the [local networks](#run-a-local-network) use `curl` on the
  host.
- **Linux on x86-64 or ARM64.** From v0.13.0 the image supports both architectures. See
  [ARM64 machines](#arm64-machines) for earlier releases.
- **Outbound HTTPS and outbound TCP 26656.** Open inbound 26656 only if other nodes should dial you.
- **Hardware** per profile in [node-requirements.md](node-requirements.md). On the DevNet a
  validator needs 2 cores, 4 GB of RAM and 20 GB of SSD.
- **The host clock synced by NTP.** CometBFT refuses a block timed 60 s or more ahead of the node's
  own clock.

---

## Join the DevNet

The node does not replay the chain from block 1. The DevNet took four upgrades in place (v0.10.0 at
height 262,701, v0.11.0 at 630,000, v0.12.0 at 942,000 and v0.13.0 at 1,165,750), and its own node keeps only the last 302,400 blocks, the
evidence window. So a new node restores a recent **state-sync snapshot**, which the DevNet offers
every 1,000 blocks, checks it against a block hash it reads from the network, and follows the chain
from there. It runs under **Cosmovisor**, as the image's entrypoint starts it, so it takes the next
governance upgrade by itself.

Run the steps in one terminal: each step uses the variables the earlier ones set. In a new terminal,
set them again first ([coming back later](#coming-back-later)).

### 1. Pull the image of the release the network runs

Download the v0.13.0 image and check the network version.

```bash
IMG=ghcr.io/saicon-network/saicon:v0.13.0
docker pull $IMG
docker run --rm --entrypoint sh $IMG -c 'saicond version; wget -qO- https://api.saicon.world/cosmos/base/tendermint/v1beta1/node_info | jq -r .application_version.version'
```

Use the image of the release the network runs. The network's own nodes can print a build name such
as `dev-1cb604f7`, which is the same v0.13.0 code. An existing node keeps its data:
[take the upgrade in place](#take-the-v0130-upgrade).

### 2. Create the node's home

Writes an empty node home, with its own node key, into a Docker volume.

```bash
NAME=saicon-mynode                 # the container and its data volume
H=/home/saicon/.saicon             # the node home inside the image
MONIKER=my-node                    # the public name of your node: choose your own
docker run --rm -v $NAME:$H $IMG init $MONIKER --chain-id saicon-devnet-1 --default-denom nscn --home $H 2>&1 \
  | grep -E '"chain_id"|"node_id"|already exists'
```

Step 10 uses `MONIKER` again, as the validator's name.

**It worked if** it prints `"chain_id": "saicon-devnet-1",` and a `"node_id"`. `genesis.json file
already exists` means the volume holds a home from an earlier attempt: pick another `NAME`, or
remove the old volume with `docker volume rm $NAME`.

### 3. Give it the network's genesis, a peer and state sync

Downloads the genesis and checks it against the published SHA-256, takes the peer from the
network's published `chain.json`, and turns state sync on with a trust height 2,000 blocks back and
the hash of that block.

```bash
docker run --rm -v $NAME:$H --entrypoint sh $IMG -c '
set -e; cd /home/saicon/.saicon/config
NET=https://raw.githubusercontent.com/saicon-network/saicon/main/chain/networks/saicon-devnet-1
RPC=https://rpc.saicon.world
wget -qO genesis.json $NET/genesis.json
wget -qO- $NET/genesis.json.sha256 | sha256sum -c
PEERS=$(wget -qO- $NET/chain.json | jq -r "[.peers.persistent_peers[] | .id + \"@\" + .address] | join(\",\")")
TRUST_HEIGHT=$(( $(wget -qO- $RPC/block | jq -r .result.block.header.height) - 2000 ))
TRUST_HASH=$(wget -qO- "$RPC/block?height=$TRUST_HEIGHT" | jq -r .result.block_id.hash)
sed -i -e "s#^persistent_peers = .*#persistent_peers = \"$PEERS\"#" \
  -e "/^\[statesync\]/,/^\[/{s#^enable = .*#enable = true#;s#^rpc_servers = .*#rpc_servers = \"$RPC:443,$RPC:443\"#;s#^trust_height = .*#trust_height = $TRUST_HEIGHT#;s#^trust_hash = .*#trust_hash = \"$TRUST_HASH\"#;s#^trust_period = .*#trust_period = \"168h0m0s\"#}" config.toml
grep "^persistent_peers = " config.toml; sed -n "/^\[statesync\]/,/^trust_period/p" config.toml | grep -v "^#"'
```

**It worked if** it prints `genesis.json: OK`, then
`persistent_peers = "d6dd52e389f126b9323cd353fd65afed2d871aaf@p2p.saicon.world:26656"`, then the
`[statesync]` section with `enable = true`, `rpc_servers = "https://rpc.saicon.world:443,…"`, your
`trust_height`, a 64-character `trust_hash` and `trust_period = "168h0m0s"`. Any other checksum than `genesis.json: OK` is a different chain:
stop there. CometBFT asks for two RPC servers for the light client that checks the snapshot; the
same one twice is accepted.

**State sync by version.** The v0.11.1 image sets `iavl-disable-fastnode = true` in
`app.toml` at each start with state sync enabled. This reads the tree directly. With IAVL
v1.2.2, a snapshot could restore the correct app hash but leave staking entries out of the
fast index, causing a halt at the first new block.

Images from v0.12.0 use IAVL v1.2.8 and leave this setting alone. New restores on those
versions need no override. Keep `true` on previously restored nodes. A binary upgrade
does not rebuild a damaged index.

### 4. Choose what it keeps, and start it

Starts the node under Cosmovisor, with the retention profile you choose.

| `NODE_PROFILE` | Keeps | For |
|---|---|---|
| `full` | every block from the snapshot on, the last 100,000 states | queries, an explorer's block and transaction pages, a sentry |
| `validator` | the last 100,000 states and the 302,400 blocks of the evidence window | signing blocks ([steps 7–10](#become-a-validator)) |
| `archive` | every block and every state from the snapshot on | historical queries at any height since you joined, audits |

Every profile offers state-sync snapshots itself, every 1,000 blocks, the last two kept.

The first command checks, without the network, that step 3 is in place on the volume: the genesis
is the DevNet's (its SHA-256 is the published one) and state sync is on. The node starts only if
both are.

```bash
docker run --rm -v $NAME:$H --entrypoint sh $IMG -c '
cd /home/saicon/.saicon/config
echo "6bb888ed3cc63498a812a967d09d456484e5959d1bae004262cd0a49c634dc61  genesis.json" | sha256sum -c &&
sed -n "/^\[statesync\]/,/^\[/p" config.toml | grep -q "^enable = true" &&
echo "step 3 is in place"' &&
docker run -d --name $NAME --restart unless-stopped -v $NAME:$H -p 26656:26656 \
  -e NODE_PROFILE=full --entrypoint /usr/local/bin/entrypoint-singlenode.sh $IMG &&
sleep 10 && docker logs $NAME 2>&1 | grep '^\[entrypoint\]'
```

**It worked if** it prints `genesis.json: OK` and `step 3 is in place`, then the container's id, and
the log shows `existing genesis found`, `retention profile: full`, the image's binary seeded
as the genesis binary and `starting node under cosmovisor`. Only v0.11.1 also logs
`state sync is on: iavl-disable-fastnode = true in app.toml`. If the check prints
`genesis.json: FAILED` (or `No such file`), or stops before `step 3 is in place`, nothing was
started: step 3 did not run or did not finish on this volume. Run it again (and step 2 first if the
volume is new), then this step.

### 5. Let the snapshot restore, then restart once

Waits until the snapshot is restored and the first block on top of it is executed, then restarts
the node once so it downloads the remaining gap at full speed. The restart runs only after that
first block.

```bash
L=$(docker logs -f $NAME 2>&1 | grep -m1 -E 'executed block|CONSENSUS FAILURE|Failed to process committed block'); echo "$L"
case "$L" in *"executed block"*) docker restart $NAME ;; *) echo "not restarted: see below" ;; esac
```

**It worked if** the first line printed contains `executed block` and a height above the
snapshot's (the log shows `Snapshot restored` just before it), and the second is the container's
name, printed by `docker restart`. On the DevNet this takes a minute or two from the start.
Otherwise the restart is skipped on purpose:

- `CONSENSUS FAILURE` or `Failed to process committed block`: the node could not execute the first
  block after the snapshot. See [common issues](#common-issues).
- An empty line: the container stopped before either. `docker logs --tail 30 $NAME` shows why.

Never restart before the first `executed block`: a node stopped between the restore and its first
block refuses to start again (*state and store height mismatch*) and has to be synced afresh.
Why the restart helps is in
[MULTINODE-JOIN.md §2](MULTINODE-JOIN.md#2-start-a-node-and-let-it-sync).

### 6. Check it has caught up

```bash
sleep 30; docker exec $NAME sh -c 'saicond status | jq "{network: .node_info.network, height: .sync_info.latest_block_height, catching_up: .sync_info.catching_up}"'
```

**It worked if** `network` is `saicon-devnet-1`, `catching_up` is `false`, and `height` is within a
block or two of the explorer's (<https://explorer.saicon.world/saicon>). `connection refused` means
the node is still starting after the restart: run it again. A full node is done here:
it follows the chain, answers queries over its own RPC, and is one more peer for the network.

### Coming back later

Steps 7 to 10 can come hours after step 6, in another terminal. Set the variables again first, with
the values you used:

```bash
IMG=ghcr.io/saicon-network/saicon:v0.13.0    # step 1
NAME=saicon-mynode                           # step 2
H=/home/saicon/.saicon                       # step 2
MONIKER=my-node                              # step 2
docker ps --filter name=$NAME --format '{{.Names}} {{.Status}}'
```

**It worked if** the last command prints your node's name and `Up …`.

### Running it day to day

- **Logs:** `docker logs --tail 50 $NAME`. Stop and start: `docker stop $NAME`, `docker start $NAME`.
- **Upgrades** take care of themselves. At an upgrade's height `saicond` halts, Cosmovisor backs up
  `data/` (keep about twice its size free), downloads the release binary the upgrade names, checks
  its SHA-256 and restarts the node on it. When an upgrade names no download, place the binary
  yourself, as [for v0.13.0](#take-the-v0130-upgrade). The binary that runs lives in the volume, not in the
  image: after an upgrade, run commands with `$H/cosmovisor/current/bin/saicond` instead of the
  image's `saicond`, which stays at the version you started with.
- **Serving RPC or REST to others** is a deliberate step, never on a validator:
  [MULTINODE-JOIN.md §7](MULTINODE-JOIN.md#7-networking-and-keys).
- **Removing the node** for good: `docker rm -f $NAME && docker volume rm $NAME`. This deletes the
  keys in the volume as well.

### Take the v0.13.0 upgrade

The DevNet runs v0.13.0 from block 1,165,750 (29 December 2026). For this upgrade each operator puts
the new binary in place. Your node keeps its data and keys. These commands copy the binary from the
release image into the node's volume:

```bash
IMG=ghcr.io/saicon-network/saicon:v0.13.0
NAME=saicon-mynode                           # step 2
H=/home/saicon/.saicon                       # step 2
docker pull $IMG
docker run --rm -v $NAME:$H --entrypoint sh $IMG -c "D=$H/cosmovisor/upgrades/v0.13.0/bin; mkdir -p \$D && cp /usr/bin/saicond \$D/saicond.new && mv \$D/saicond.new \$D/saicond && \$D/saicond version"
```

**It worked if** it prints `v0.13.0`. A node waiting at the upgrade block finds the file within a
minute, backs up its data and continues by itself. Check it after two minutes:

```bash
docker exec $NAME sh -c 'wget -qO- http://localhost:26657/abci_info | jq -r ".result.response | .version, .last_block_height"'
```

**It worked if** the first line is `v0.13.0` and the height grows when you run it again. If the
container is stopped, start it with `docker start $NAME`.

### ARM64 machines

From v0.13.0 the image is published for both `linux/amd64` and `linux/arm64`.
Docker selects the native image automatically. Run `unset DOCKER_DEFAULT_PLATFORM` if
you previously forced emulation.

Images through v0.12.0 support only `linux/amd64`. On ARM64, run
`export DOCKER_DEFAULT_PLATFORM=linux/amd64` before pulling and running an earlier image.
Emulation is slower. For a validator on these releases, use the native Linux ARM64 binary
([MULTINODE-JOIN.md §2, from the binary](MULTINODE-JOIN.md#from-the-binary)), checked against the
release's `SHA256SUMS`. For v0.11.x binaries, set `iavl-disable-fastnode = true`
in `app.toml` before the first start. A v0.11.x node that state-syncs without it can halt on its first block ([common issues](#common-issues)).

---

## Become a validator

What a validator meets, in short, by version:

| Rule | v0.11.x | v0.12.0 and later (current DevNet) |
|---|---|---|
| Own stake to enter | at least **2,000 SCN** | unchanged |
| Lock-up | your own stake is **locked for 60 days** after it bonds | **none**, unless you commit to one at registration; a lock recorded before v0.12.0 runs to its recorded expiry |
| Leaving | withdraw all of your own stake once the lock has run out; it comes back after the 21-day unbonding | `saicond tx validatorregistry request-exit --from operator`: unless deferred by the exit limits, the exit takes effect in the first block after the next epoch boundary (T0), the validator signs T0 and T0 + 1 for the last time and no block from T0 + 2 on, and your own stake comes back in one piece **50 days after T0** (`saicond q validatorregistry held-exits` shows when); your delegators keep the 21-day unbonding, and until your stake is back the validator cannot be unjailed |
| Commission | check your validator's rate | 5%–20% by default. Check `saicond q stakeengine commission-bounds`. Your declared maximum cannot exceed the ceiling. |
| PoP rewards | bonded, ACTIVE, compliant and holding Empirical Points | also in the consensus set. Check `saicond q selection active-set`. |
| Fee distribution | by stake-based consensus power | by actual commit power, including transition limits. The DevNet accepts zero-fee transactions. |

The full table, with the errors you see when a rule refuses you, is
[MULTINODE-JOIN.md §5](MULTINODE-JOIN.md#5-the-rules-your-validator-meets).

A validator in production sits behind two sentries and never takes the public peer of step 3:
[MULTINODE-JOIN.md §7](MULTINODE-JOIN.md#run-the-validator-behind-sentries). The steps below are
the single-machine form, which the DevNet accepts. In this form your validator's IP address is
public: the validator peers with the DevNet's own node, whose public RPC lists every peer in
`/net_info` with its IP. The sentry layout is what keeps it private. In a new terminal, set the
variables first ([coming back later](#coming-back-later)).

### 7. Run the node on the validator profile

Restarts the synced node on the validator profile. If step 4 already used
`NODE_PROFILE=validator`, skip this step.

```bash
docker stop $NAME && docker rm $NAME
docker run -d --name $NAME --restart unless-stopped -v $NAME:$H -p 26656:26656 \
  -e NODE_PROFILE=validator --entrypoint /usr/local/bin/entrypoint-singlenode.sh $IMG
sleep 10; docker logs $NAME 2>&1 | grep 'retention profile'
```

`docker stop` lets the node shut down cleanly, and `docker rm` removes only the container: the
volume keeps the synced chain, and the profile is applied on every start. Run step 6 again once it
is up.

**It worked if** the log line reads `retention profile: validator`.

### 8. Create the operator key

```bash
docker exec -it $NAME saicond keys add operator --home $H
docker exec -it $NAME saicond keys show operator --bech val -a --home $H
```

The first command asks for a passphrase twice: the key is stored encrypted in the volume, and every
later `keys` or `tx` command asks for it again. **It then prints a 24-word mnemonic, the only way
back to the key.** Write it down on paper, offline. Never paste it into a chat, an issue, a file or a
ticket, and never photograph it.

**It worked if** the first command prints `address: saicon1…` (your account address) and the second a
`saiconvaloper1…` address (your validator address).

### 9. Check your balance and entity attestation

The example uses a 2,000 SCN self-bond. Allow an extra 100 SCN as a buffer. The account has to
hold these SCN before this step. The validator becomes active once its entity is attested.

```bash
docker exec $NAME saicond q bank balances <your-saicon1-address> --home $H
docker exec $NAME saicond q entityregistry validator-entity <your-saiconvaloper1-address> --home $H
```

**It worked if** the balance shows at least `210000000000` `nscn`, and the entity query, which
prints `{}` before, shows `attested: true` and an `entity_id` once the attestation has landed. The
attestation may come before or after step 10.

### 10. Register the validator

Writes the validator description inside the container, with the node's consensus key as `pubkey`
and `MONIKER` from step 2 as its name, and sends `create-validator` with the 2,000 SCN self-bond.

```bash
docker exec -e MONIKER="$MONIKER" $NAME sh -c 'cat > /home/saicon/.saicon/config/validator.json <<EOF
{
  "pubkey": $(saicond comet show-validator --home /home/saicon/.saicon),
  "amount": "200000000000nscn",
  "moniker": "$MONIKER",
  "commission-rate": "0.05",
  "commission-max-rate": "0.20",
  "commission-max-change-rate": "0.01",
  "min-self-delegation": "1"
}
EOF
cat /home/saicon/.saicon/config/validator.json'
docker exec -it $NAME saicond tx staking create-validator $H/config/validator.json --from operator \
  --chain-id saicon-devnet-1 --fees 0nscn --gas 600000 --home $H
```

`--gas 600000` is needed: `create-validator` uses just over the 200,000 default (203,389 measured on
v0.10.0), and fees are zero on the DevNet, so the higher limit costs nothing.

```bash
docker exec $NAME saicond q tx <txhash> --home $H
docker exec $NAME saicond q validatorregistry validator <your-saiconvaloper1-address> --home $H
```

**It worked if** the transaction shows `code: 0` (a `code: 0` at broadcast only means the mempool
took it; the query by hash is the result), and the registry shows `STATUS_BONDING` until the entity
is attested, then `STATUS_ACTIVE`. The validator earns once it is in the bonded set, `ACTIVE`,
compliant and has Empirical Points, which accrue over closed epochs of 100 blocks. From
v0.12.0 it must also hold a place in the consensus set. The PoP reward is paid
through the standard staking rewards: commission to you, the rest to your delegators, your own
self-delegation included. One transaction collects your commission and your self-delegation's
share:

```bash
docker exec -it $NAME saicond tx distribution withdraw-rewards <your-saiconvaloper1-address> --commission \
  --from operator --chain-id saicon-devnet-1 --fees 0nscn --home $H
```

It uses about 124,000 gas (measured on v0.11.0), inside the 200,000 default. `--chain-id` is
needed on every `tx`: `init` leaves `chain-id = ""` in `client.toml`, and a transaction without it
fails with `chain ID required but not specified`.

Taking part in the shadow VRF draw is optional and costs nothing to skip:
[MULTINODE-JOIN.md §5](MULTINODE-JOIN.md#the-vrf-key-and-the-shadow-draw-v0100).

---

## Run a local network

Each of these runs a chain of its own, from a fresh genesis, on your machine only.

### One node, from the published image

```bash
docker run -d --name saicon-local -p 26657:26657 -p 1317:1317 \
  --entrypoint /usr/local/bin/entrypoint-singlenode.sh ghcr.io/saicon-network/saicon:v0.13.0
sleep 20; curl -s localhost:26657/status | grep -o '"latest_block_height":"[0-9]*"'
```

With no genesis in the node's home, the entrypoint writes one: chain-id `saicon-localnet-1`, one validator
holding 1,000,000 SCN, its entity attested in genesis, RPC on `26657` and REST on `1317`. **It
worked if** `latest_block_height` grows between two runs of the `curl`. Remove it with
`docker rm -f saicon-local`; without a named volume, the chain goes with the container.

### One node, built from source

```bash
docker compose -f chain/docker-compose.yml up -d          # builds saicond:dev on first run
curl -s localhost:26657/health          # {"jsonrpc":"2.0","id":-1,"result":{}} when healthy
curl -s localhost:26657/status | grep -o '"latest_block_height":"[0-9]*"'   # grows
docker compose -f chain/docker-compose.yml down -v         # stop; -v also drops the chain
```

The same entrypoint as above, run on an image built from your checkout (`golang:1.25-alpine`, so
the first `up` takes a few minutes). Data lives in the `chain_saicon-data` volume; container
`saicon-node`; chain-id `saicon-localnet-1`.

### Three validators

```bash
docker compose -f chain/docker-compose.testnet.yml up -d --build
curl -s localhost:26657/validators | grep -o '"total":"[0-9]*"'     # "total":"3"
curl -s localhost:26657/net_info   | grep -o '"n_peers":"[0-9]*"'   # "n_peers":"2"
docker compose -f chain/docker-compose.testnet.yml down -v
```

`genesis-init` builds one genesis for three validators and exits; `node0`, `node1` and `node2` then
start and peer by service name. Chain-id `saicon-testnet-1`. RPC on `26657`, `26658` and `26659`
(node0 to node2), REST on `1317` from node0 only. It is a laboratory: all three keys sit in one
shared volume. `up` without `down -v` first reuses the existing genesis. Two overlays of this file
add a fourth node on the archive profile (`chain/docker-compose.testnet.archive.yml`, checked by
`chain/scripts/test-node-profiles.sh`) and the sentry layout
([MULTINODE-JOIN.md §7](MULTINODE-JOIN.md#run-the-validator-behind-sentries)).

---

## Build from source

Go 1.25: `chain/go.mod` declares `go 1.25.10`, and the release binaries are built with it.

```bash
cd chain
go build ./...
go install ./cmd/saicond                  # into ~/go/bin/saicond
saicond version                           # with ~/go/bin on PATH
docker build -t saicond:dev -f Dockerfile .   # the node image, as the compose files build it
```

The release binaries for Linux (amd64, arm64) and macOS (arm64), with their `SHA256SUMS`, are on
the release page: <https://github.com/saicon-network/saicon/releases/tag/v0.13.0>. Building, testing
and the module layout: [chain/README.md](../README.md).

---

## Common issues

| Symptom | Cause, and the fix |
|---|---|
| `no matching manifest for linux/arm64/v8` on `docker pull` | On ARM64 through v0.12.0, run `export DOCKER_DEFAULT_PLATFORM=linux/amd64` ([ARM64 machines](#arm64-machines)) |
| `validator set is empty after InitGenesis`, and the container restarts over and over | the genesis is the one `init` wrote: step 3 did not run, and the node was started without the check of step 4. Remove the container and the volume and start again from step 2 |
| the log shows `initializing single-node chain` | the volume held no node home at all when the entrypoint started (steps 2 and 3 never ran on it), so it wrote a private chain: as above |
| `BeginBlocker failed error="validator does not exist"`, then `CONSENSUS FAILURE!!!` (the node halts) or `Failed to process committed block` (the process exits and Docker restarts it), on the first block after the snapshot, **on the v0.11.0 image** | `app.toml` lacks `iavl-disable-fastnode = true`: the v0.11.0 image does not set it, the v0.11.1 image does. Set it and start again; the node executes the block and goes on: `docker stop $NAME`, then `docker run --rm -v $NAME:$H --entrypoint sed $IMG -i 's#^iavl-disable-fastnode = .*#iavl-disable-fastnode = true#' $H/config/app.toml`, then `docker start $NAME`. In a new terminal, set the variables first ([coming back later](#coming-back-later)). The same error on the v0.11.1 image: report it, with `docker logs --tail 50 $NAME` |
| `chain ID required but not specified` on a `tx` | `--chain-id saicon-devnet-1` is missing: `init` leaves the client's `chain-id` empty |
| `state and store height mismatch` after a restart | the node was stopped between the snapshot and its first block (step 5). Remove the container and the volume and start again from step 2 |
| `set min gas price in app.toml or flag or env variable` | `saicond start` was run by hand without `--minimum-gas-prices 0nscn`; the entrypoint passes it |
| `catching_up` stays `true`, `n_peers` is 0 | the peer was not reached: outbound 26656 blocked, or the host clock is off |
| `sh: curl: not found` inside the container | the image has `wget` and `jq`, not `curl` |
| port already allocated | another node, or the local compose, holds `26656`, `26657` or `1317`: stop it, or change the host side of `-p` |

More, for validators: [MULTINODE-JOIN.md §8](MULTINODE-JOIN.md#8-troubleshooting).
