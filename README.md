# SAICON

SAICON is a Layer 1 blockchain built on **Proof of Decentralization (PoD)**.
**Proof of Participation (PoP)** is a component of PoD. It measures validator contributions
such as signing blocks, producing blocks and participating in governance.
SAICON uses Cosmos SDK v0.53 and CometBFT.

- Binary `saicond` · base denom `nscn` (display `SCN`, 1 SCN = 100,000,000 nscn) · bech32 prefix `saicon`
- Supply ceiling 21,000,000 SCN; issuance goes through a single path (`x/rewards`)
- Custom modules: `x/validatorregistry`, `x/compliance`, `x/participation`, `x/rewards`,
  `x/stakeengine`, `x/delegationrouter`, `x/entityregistry`, `x/randomness`, `x/selection`
- Companion service: an indexer (the scoreboard API)

## Status

**v0.13.0 is a DevNet release.** The active set has up to 53 seats by ranking and 22 by
lottery. In selected
mode, voting power reflects participation and stake, subject to safety limits. The scoreboard
reports the active mode and each validator's seat.

Transaction fees follow consensus power in the block commit. The PoP issuance pool is divided
equally among eligible validators before commission and delegation splits. A validator can
request exit for the next epoch boundary. Its own stake returns 50 days after exit. Existing locks
keep their expiry, and delegators keep the 21-day unbonding period. Epoch ids stay continuous, and
exits are paced by consensus power, so the network keeps its signing capacity.

Already running a node? See
[Take the v0.13.0 upgrade](chain/docs/RUN_A_NODE.md#take-the-v0130-upgrade).

DevNet coins have no monetary value. See the [development guide](chain/docs/DEVELOPMENT.md)
for protocol details and the [changelog](chain/CHANGELOG.md) for the upgrade procedure.

## Quick start

You need Docker with the Compose plugin. A single local node, using the public image:

```bash
docker run -d --name saicon -p 26657:26657 -p 1317:1317 \
  --entrypoint /usr/local/bin/entrypoint-singlenode.sh \
  ghcr.io/saicon-network/saicon:v0.13.0
```

The entrypoint creates a fresh single-validator chain on first start; `docker rm -f saicon`
removes it.

or build from source (this is what the compose file does):

```bash
git clone https://github.com/saicon-network/saicon.git
cd saicon
docker compose -f chain/docker-compose.yml up -d
```

Blocks start in 10 to 20 seconds. Host ports: RPC 26657, REST 1317.

```bash
curl -s localhost:26657/health  # {"jsonrpc":"2.0","id":-1,"result":{}} = OK
curl -s localhost:26657/status | grep latest_block_height
docker compose -f chain/docker-compose.yml down -v      # stop and wipe
```

A local three-validator network: `docker compose -f chain/docker-compose.testnet.yml up -d --build`.
Building the binary without Docker needs Go 1.25: `cd chain && go build ./cmd/saicond`.
The full guide is [chain/docs/RUN_A_NODE.md](chain/docs/RUN_A_NODE.md); hardware guidance is in
[chain/docs/node-requirements.md](chain/docs/node-requirements.md).

## Join the DevNet

The [quick start](chain/docs/QUICKSTART.md) joins it as a full node in three pasted blocks of commands.
[chain/docs/RUN_A_NODE.md](chain/docs/RUN_A_NODE.md#join-the-devnet) has the commands to join the
running DevNet from an empty node: the genesis and a peer, a state-sync snapshot, then tokens and a
validator. [chain/docs/MULTINODE-JOIN.md](chain/docs/MULTINODE-JOIN.md) gives the reasoning, the
validator's rules and the sentry layout. Its rehearsal script, `chain/scripts/rehearse-join.sh`,
plays three operators on one machine in about two minutes: one starts a network, and the other two
each take its genesis and a peer, sync, get tokens and register a validator. Its nodes join a
young local chain from genesis and catch up by replaying its blocks, so the state sync a DevNet
node uses is not part of it.

## Where to read

| You want to | Read |
|---|---|
| Understand the chain, its formulas and open gaps | [chain/docs/DEVELOPMENT.md](chain/docs/DEVELOPMENT.md) |
| See why it is built the way it is | [Architecture decision records](chain/docs/adr/) |
| Build an application or wallet against it | [chain/docs/integration/READ_AND_WALLET_API.md](chain/docs/integration/READ_AND_WALLET_API.md) |
| Read the papers | [docs/papers/](docs/papers/README.md): whitepaper and litepaper (English and Chinese) |
| Work on the code | [chain/README.md](chain/README.md) and [CONTRIBUTING.md](CONTRIBUTING.md) |
| Run the demos | `chain/scripts/demo-*.sh` (each narrates what it does) |

## Repository layout

```
.
├── chain/            the node (Go): app wiring, custom modules in x/, protobuf, Docker, scripts
│   ├── cmd/saicond/  binary entrypoint
│   ├── app/          Cosmos SDK app wiring
│   ├── x/            custom modules
│   ├── proto/        .proto definitions
│   ├── scripts/      demos and operator tools
│   └── docs/         development guide, operator guides, ADRs, integration API
├── indexer/          off-chain indexer: the scoreboard API (Go)
├── docs/papers/      white paper and lite paper
└── .github/          CI, container image and release workflows
```

## Contributing and security

Read [CONTRIBUTING.md](CONTRIBUTING.md). This repository is a release mirror: changes are
reviewed and land through the main repository, then appear in the next release. To report a
vulnerability, follow [SECURITY.md](SECURITY.md); do not open a public issue for it. Everyone
taking part is expected to follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE). The licenses of the
third-party code linked into `saicond` travel with every release archive (`third_party/`) and
with the node image (`/usr/share/licenses/saicon`); `chain/scripts/third-party-licenses`
produces them.
