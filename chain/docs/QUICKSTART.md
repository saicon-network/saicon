# Run a SAICON node: quick start

Three blocks of commands, pasted one after the other, give you a full node that follows the SAICON
DevNet, the network's shared test chain. It keeps its own copy of the chain, checks every new block
and is one more peer for the network. The same node can later become a validator. SAICON is a
standard Cosmos SDK chain, so Keplr and the usual tools work with it. This page explains nothing it
does not need to; [RUN_A_NODE.md](RUN_A_NODE.md) explains each step.

The DevNet runs v0.13.0. To update a node that already runs v0.12.0, follow
[Take the v0.13.0 upgrade](RUN_A_NODE.md#take-the-v0130-upgrade).
Keep both `IMG` assignments on the same release.

## What you need

- A Linux server (x86-64 or ARM64) with [Docker](https://docs.docker.com/engine/install/). Nothing else: every
  other tool runs inside the node's image.
- Port `26656` open (the port nodes talk to each other on).
- 2 CPU cores, 4 GB of RAM and 20 GB of SSD: the DevNet column of
  [node-requirements.md](node-requirements.md).
- The server's clock kept right by NTP, as most servers already do. With a wrong clock the node
  finds no peers.
- From v0.13.0 Docker selects a native image for `linux/amd64` or `linux/arm64`. On ARM64
  (including Apple silicon) with images through v0.12.0, run `export DOCKER_DEFAULT_PLATFORM=linux/amd64`
  first for emulation. Run `unset DOCKER_DEFAULT_PLATFORM` when switching to a native image.
- Paste into `bash`. On a Mac, type `bash` first: the default shell there reads the comments as
  commands.

Use one terminal for all three blocks: each block uses the names the first one sets.

## Block 1: Prepare the node

Sets the names, downloads the node's software and prepares the node's data in a Docker volume: the
network's first block (its *genesis*, checked against its published fingerprint), a peer to connect
to, and a recent copy of the chain to start from, so the node does not replay the chain from block 1.
Change `MONIKER` to your node's public name.

```bash
IMG=ghcr.io/saicon-network/saicon:v0.13.0   # the node's software
NAME=saicon-mynode                          # your container and its data volume
H=/home/saicon/.saicon                      # the node's folder inside the container
MONIKER=my-node                             # change me: your node's public name, any letters, no " or \

if docker volume inspect $NAME >/dev/null 2>&1 || docker container inspect $NAME >/dev/null 2>&1; then
  echo "STOP: a node named $NAME already exists. Set another NAME, or remove it with its data: docker rm -f $NAME; docker volume rm $NAME"
elif printf %s "$MONIKER" | grep -q '["\]'; then
  echo "FAILED: MONIKER may not contain a double quote or a backslash. Change it and paste this block again."
elif docker pull -q $IMG && docker run --rm -v $NAME:$H -e MONIKER="$MONIKER" --entrypoint sh $IMG -c '
set -e
NET=https://raw.githubusercontent.com/saicon-network/saicon/main/chain/networks/saicon-devnet-1
RPC=https://rpc.saicon.world
# The software must carry the release the network runs.
MINE=$(saicond version)
THEIRS=$(wget -qO- $RPC/abci_info | jq -r .result.response.version)
case "$THEIRS" in v[0-9]*) ;; *) echo "cannot reach the network: check this server can open HTTPS sites"; exit 1 ;; esac
echo "software $MINE, network $THEIRS"
[ "$(echo $MINE | cut -d. -f1,2)" = "$(echo $THEIRS | cut -d. -f1,2)" ] || { echo "the network runs another release: see RUN_A_NODE.md step 1"; exit 1; }
# Create the node: its folder and its own node key.
saicond init "$MONIKER" --chain-id saicon-devnet-1 --default-denom nscn --home /home/saicon/.saicon >/tmp/init.log 2>&1 || { cat /tmp/init.log; exit 1; }
cd /home/saicon/.saicon/config
# The genesis, checked against the published and the expected fingerprint.
wget -qO genesis.json $NET/genesis.json
wget -qO- $NET/genesis.json.sha256 | sha256sum -c
echo "6bb888ed3cc63498a812a967d09d456484e5959d1bae004262cd0a49c634dc61  genesis.json" | sha256sum -c
# The peer, and the recent copy of the chain to start from (state sync, trusted 2,000 blocks back).
PEERS=$(wget -qO- $NET/chain.json | jq -r "[.peers.persistent_peers[] | .id + \"@\" + .address] | join(\",\")")
TRUST_HEIGHT=$(( $(wget -qO- $RPC/block | jq -r .result.block.header.height) - 2000 ))
TRUST_HASH=$(wget -qO- "$RPC/block?height=$TRUST_HEIGHT" | jq -r .result.block_id.hash)
{ [ -n "$PEERS" ] && [ "$PEERS" != null ] && [ "$TRUST_HEIGHT" -gt 0 ] && echo "$TRUST_HASH" | grep -qE "^[0-9A-F]{64}$"; } ||
  { echo "could not read the peer or a recent block from the network: paste this block again"; exit 1; }
sed -i -e "s#^persistent_peers = .*#persistent_peers = \"$PEERS\"#" \
  -e "/^\[statesync\]/,/^\[/{s#^enable = .*#enable = true#;s#^rpc_servers = .*#rpc_servers = \"$RPC:443,$RPC:443\"#;s#^trust_height = .*#trust_height = $TRUST_HEIGHT#;s#^trust_hash = .*#trust_hash = \"$TRUST_HASH\"#;s#^trust_period = .*#trust_period = \"168h0m0s\"#}" config.toml
sed -n "/^\[statesync\]/,/^\[/p" config.toml | grep -q "^enable = true"
echo "peer $PEERS, starting from block $TRUST_HEIGHT"'; then
  echo "READY: node prepared"
else
  docker volume rm $NAME >/dev/null 2>&1   # nothing half-made is kept
  echo "FAILED: nothing was kept. Read the error above, then paste this block again."
fi
```

**Good:** the last line is `READY: node prepared`, after `genesis.json: OK` twice. Anything else
ends in `STOP` or `FAILED` and starts nothing.

## Block 2: Start it

Starts the node in the background. It first restores the recent copy of the chain, then runs its
first new block on top of it, usually a minute or two after the start. Then it restarts once, which
makes it download the rest at full speed. The node keeps running, also after a reboot, until you stop
it.

```bash
if docker run -d --name $NAME --restart unless-stopped -v $NAME:$H -p 26656:26656 \
     -e NODE_PROFILE=full --entrypoint /usr/local/bin/entrypoint-singlenode.sh $IMG >/dev/null; then
  echo "started, waiting for the first block (a minute or two)..."
  L=$(docker logs -f $NAME 2>&1 | grep -m1 -E 'executed block|CONSENSUS FAILURE|Failed to process committed block')
  case "$L" in
    *"executed block"*) docker restart $NAME >/dev/null && echo "RUNNING: $NAME runs and is catching up with the network" ;;
    *) echo "PROBLEM: the node did not run its first block. Its last lines:"
       docker logs --tail 20 $NAME
       docker stop $NAME >/dev/null
       echo "PROBLEM: $NAME is stopped. Look these lines up in Common issues (RUN_A_NODE.md), or ask with them."
       echo "To start over: docker rm -f $NAME; docker volume rm $NAME, then paste Block 1 again." ;;
  esac
else
  [ "$(docker inspect -f '{{.State.Status}}' $NAME 2>/dev/null)" = created ] && docker rm $NAME >/dev/null
  echo "FAILED: the node did not start. Usually port 26656 is taken by another program, or a container named $NAME already exists (docker ps -a)."
fi
```

**Good:** the last line starts with `RUNNING`. After `PROBLEM`, the block stops the node, because a
node restarted before its first block has to be set up again from Block 1 anyway. After `FAILED`,
nothing was started: free the port or pick another `NAME`, then paste the block again.

## Block 3: Check it caught up

Asks your node and the network for their latest block every 15 seconds, until yours has caught up.

```bash
if [ "$(docker inspect -f '{{.State.Running}}' $NAME 2>/dev/null)" != true ]; then
  echo "not running: paste Block 2 first (or docker start $NAME)"
else docker exec $NAME sh -c '
for i in $(seq 40); do
  S=$(saicond status 2>/dev/null) && MINE=$(echo "$S" | jq -r .sync_info.latest_block_height) &&
    CATCHING=$(echo "$S" | jq -r .sync_info.catching_up) || { MINE=starting; CATCHING=true; }
  NET=$(wget -qO- https://rpc.saicon.world/status | jq -r .result.sync_info.latest_block_height)
  echo "your node: $MINE   network: $NET   catching_up: $CATCHING"
  if [ "$CATCHING" = false ] && [ "$NET" -gt 0 ] 2>/dev/null && [ "$MINE" -gt 0 ] 2>/dev/null &&
     [ $((NET - MINE)) -le 3 ]; then echo "SYNCED: your node follows the DevNet"; exit 0; fi
  sleep 15
done
echo "not caught up after 10 minutes: paste this block again, or see Common issues (RUN_A_NODE.md)"'
fi
```

**Good:** `catching_up: false`, your height within a few blocks of the network's, and
`SYNCED: your node follows the DevNet`. The first lines can say `starting` while the node comes back
from its restart. On the DevNet the node usually catches up within a few minutes of Block 2. You can
also compare with the explorer: <https://explorer.saicon.world/saicon>.

## Every day

A new terminal forgets the names. Set them again first, with the values you used:

```bash
IMG=ghcr.io/saicon-network/saicon:v0.13.0; NAME=saicon-mynode; H=/home/saicon/.saicon
docker ps -a --format '{{.Names}} {{.Status}}' | grep "^$NAME "   # your node, "Up ..."
```

- **Logs:** `docker logs --tail 50 $NAME`
- **Stop and start:** `docker stop $NAME`, then `docker start $NAME`. The chain stays in the volume.
- **Updates:** network upgrades install themselves. At the height the network agreed on, the node
  fetches the new release into its volume and goes on; you need no new image for that. A newer image
  changes only the start script and the tools around the node, never the node software already in
  the volume. Take one when a release note asks you to: set `IMG` to its tag, then
  `docker pull $IMG && docker stop $NAME && docker rm $NAME`, and paste the `docker run` line of
  Block 2 (its first two lines, without `if` and `then`). The volume keeps the chain.
- **Remove it for good:** `docker rm -f $NAME && docker volume rm $NAME`. This deletes the node's
  data, keys included.

## Want to be a validator?

A validator, a node that signs blocks, needs at least 2,000 SCN of its own stake, locked for 60 days
after it bonds, and the attestation of the entity it belongs to. Three steps, on the node you have:
restart it on the validator profile; create an operator key, which prints a 24-word recovery phrase;
then fund the operator account with at least 2,000 SCN of your own and register the validator. It
becomes active once its entity is attested. The commands,
and how to keep the recovery phrase safe, are in
[RUN_A_NODE.md, Become a validator](RUN_A_NODE.md#become-a-validator).

## Something went wrong

Look up the message in [RUN_A_NODE.md, Common issues](RUN_A_NODE.md#common-issues). If it is not
there, open a **Node operator question** at
<https://github.com/saicon-network/saicon/issues/new/choose>, with the block you pasted and the last
lines it printed. Never paste a recovery phrase or a key there.
