# Pull request: add SAICON DevNet to cosmos/chain-registry

Submission is deferred beyond S11. Before submitting, refresh the package against the running
network and verify the release checksums. The files under `testnets/saicondevnet/` use the
registry's required directory name, matching `chain_name`.

## Title

```
Add SAICON DevNet (saicondevnet) testnet
```

## Body

```
Adds SAICON DevNet to `testnets/saicondevnet/`: `chain.json`, `assetlist.json` and the SCN logo.

SAICON is a Proof-of-Decentralization chain on Cosmos SDK 0.53.8 and CometBFT 0.38.25. The DevNet has
been live since 22 Oct 2026 and is public.

- Chain: `saicon-devnet-1`, bech32 prefix `saicon`, daemon `saicond`, slip44 118, `network_type: devnet`.
- Token: SCN, base denom `nscn` (exponent 0), display `SCN` (exponent 8). Zero minimum gas price.
  The same metadata is in the chain's own bank denom metadata.
- Endpoints (provider SAICON): RPC https://rpc.saicon.world, REST https://api.saicon.world,
  persistent peer `d6dd52e389f126b9323cd353fd65afed2d871aaf@p2p.saicon.world:26656`.
  No gRPC endpoint is listed.
- Explorer: https://explorer.saicon.world/saicon (ping.pub kind).
- Codebase: https://github.com/saicon-network/saicon, recommended `v0.11.1`, compatible `v0.11.0` and
  `v0.11.1`. The binaries are the v0.11.1 release assets for linux/amd64, linux/arm64 and
  darwin/arm64, each with its SHA-256 as `?checksum=sha256:`; the values equal the release's
  `SHA256SUMS`.
- Genesis: https://raw.githubusercontent.com/saicon-network/saicon/main/chain/networks/saicon-devnet-1/genesis.json
  (SHA-256 `6bb888ed3cc63498a812a967d09d456484e5959d1bae004262cd0a49c634dc61`, published next to it).
- Logo: `images/scn.png` (512x512, 18 KB) and `images/scn.svg`, the SAICON mark on a square tile.

Checks run locally on a clone of the current master with these files added:
`chain-registry validate --registryDir . --logLevel error` (the CLI version CI pins, 1.47.0)
passes, `npx eslint` on the JSON passes, `validate_data.mjs` (offline mode) reports nothing for `saicondevnet`,
the image checks (square, under 250 KB, authentic PNG) hold, and the RPC `/status` and REST
`/cosmos/base/tendermint/v1beta1/syncing` paths the daily endpoint test uses both answer 200.

I did not add a `versions.json`; the registry's sync job generates it from `chain.json`.
I did not add the endpoints to the daily test whitelist in `.github/workflows/tests/apis.py`.
```

## Commands

From the owner's public account (`gh` logged in as that account). `SRC` is this directory in a
checkout of the public repository that carries it; adjust the path.

```bash
set -e
SRC=<path-to-saicon>/chain/networks/chain-registry/testnets/saicondevnet

# fork (idempotent) and clone the fork
gh repo fork cosmos/chain-registry --clone=false
ME=$(gh api user -q .login)
git clone --depth 1 "https://github.com/$ME/chain-registry" && cd chain-registry
git remote add upstream https://github.com/cosmos/chain-registry
git fetch --depth 1 upstream master && git checkout -b add-saicondevnet upstream/master

# add exactly four files
mkdir -p testnets/saicondevnet/images
cp "$SRC/chain.json" "$SRC/assetlist.json" testnets/saicondevnet/
cp "$SRC/images/scn.png" "$SRC/images/scn.svg" testnets/saicondevnet/images/

# the files must be the ones that were reviewed
shasum -a 256 testnets/saicondevnet/chain.json testnets/saicondevnet/assetlist.json testnets/saicondevnet/images/*
#   c989d08b2a391f532d63679acd94ee2ddfeae44acfec24b8fdc9303f3e7c5574  chain.json
#   8e0eaf3e0afb79048010428bd4593609dba29512227019b56fcac942ab169058  assetlist.json
#   f56f2f6ed16c3bc73a7b61095c69e7ebb445963133c0c0d9ec39ea29f4058670  images/scn.png
#   46d618f74c10f07c2c1419f2cf17d24aa979651a0cb208e9a1453990ebe75d7d  images/scn.svg

# the registry's own validator, as CI runs it
npx --yes @chain-registry/cli@1.47.0 validate --registryDir . --logLevel error

git add testnets/saicondevnet
git status --short            # expect 4 added files, nothing else
git commit -m "Add SAICON DevNet (saicondevnet) testnet"
git push -u origin add-saicondevnet

gh pr create --repo cosmos/chain-registry --base master --head "$ME:add-saicondevnet" \
  --title "Add SAICON DevNet (saicondevnet) testnet" \
  --body "$(awk '/^## Body$/{f=1;next} f&&/^```$/{n++;next} f&&n==1{print} n==2{exit}' "$SRC/../../PR.md")"
```

The body is read from this file: the awk line prints what sits between the two code fences under
"Body".

Before running: re-read `https://api.saicon.world/cosmos/base/node/v1beta1/node_info` and the
SHA256SUMS of the release named in `chain.json`; if the DevNet has moved on, apply the next
section first. The logo URLs in the two JSON files name the registry's own path and answer 404
until the pull request merges; that is expected and is what CI's file-existence check resolves
against the pull request's tree.

## When the DevNet takes v0.12.0 (follow-up pull request)

The change is mechanical and touches only `testnets/saicondevnet/chain.json`:

1. `codebase.recommended_version` to `v0.12.0` and `compatible_versions` to `["v0.12.0"]`, after the
   DevNet has passed the upgrade height. New nodes join by state sync at the current height
   (`chain/docs/RUN_A_NODE.md`), so they never replay the old state machine.
2. `codebase.binaries`: the three URLs and checksums from the v0.12.0 release's `SHA256SUMS`
   (`saicond_v0.12.0_{linux_amd64,linux_arm64,darwin_arm64}`, raw executables, each URL ending in
   `?checksum=sha256:<hash>`).
3. `codebase.sdk.version`, `codebase.consensus.version`, `codebase.language.version`: take them from
   the v0.12.0 `go.mod` (check whether the SDK, CometBFT or Go lines moved since v0.11.1).
4. `codebase.genesis.genesis_url` and the peer id change only if the DevNet restarts from a fresh
   genesis; the v0.12.0 upgrade is a chain upgrade, not a restart.
5. `staking.lock_duration` follows the DevNet's `unbonding_time` (1814400s today); S11 does not change it.
6. Nothing in `assetlist.json` or `images/` changes. A `versions.json` is optional and generated.

Re-run the same validation and the live checks, then use the commands above with branch name
`update-saicondevnet-v0.12.0` and title `Update SAICON DevNet to v0.12.0`.
