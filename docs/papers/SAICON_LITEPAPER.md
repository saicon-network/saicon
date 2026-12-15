# SAICON

**A Proof-of-Decentralization Blockchain**

Lite Paper

*A short introduction to the SAICON protocol. The white paper is the authoritative
specification.*

---

## SAICON in one paragraph

SAICON is a Layer-1 blockchain. Its **Proof of Decentralization (PoD)** protocol limits the
stake and validator seats one operator can control. **Proof of Participation (PoP)** is the
component of PoD that measures uptime, block quality and governance votes. A validator’s
record shapes its reputation and its chances of winning a seat. Eligible validators share epoch
issuance equally. Transaction fees follow consensus power. Before each mint, the chain
checks the supply ceiling of 21 million SCN.

## The problem

In ordinary proof-of-stake, capital compounds. The largest stakes earn the most, buy more, and
end up controlling a third of the network between ten operators. And on such a network, running
a validator well and merely running one pay exactly the same.

## The idea

Separate the two jobs stake does. **Stake admits you** — a self-bond of 2,000 SCN that stays
bonded while the validator runs and comes back 50 days after it leaves, so a real operator with
real exposure stands behind every node. **Stake contributes to consensus power.**
**Participation shapes selection.** Every node can verify the signatures, proposer turns
and governance votes that PoP uses to score each validator.

## How a validator earns

1. **Register** with a 2,000 SCN self-bond. There is no mandatory lock-up. You leave by
   requesting an exit: it takes effect at the next epoch boundary, and your self-bond comes back
   50 days later. Delegators keep the network's 21-day unbonding period.

2. **Participate.** Each epoch produces a participation score from uptime, block quality and
   governance votes.

3. **Build reputation.** The score is smoothed into a reputation that falls fast and recovers
   slowly: a validator scored zero for three epochs needs ten epochs of perfect participation to
   become eligible again. Reputation is cheap to lose and expensive to regain — on purpose. A node
   that stops signing is suspended before it gets that far, which freezes its reputation; and an
   active validator without a seat is not scored, so a reputation too low to be eligible climbs
   back toward its starting value each epoch until the validator can be selected again.

4. **Be selected.** The active set is designed for 75 seats, the final size fixed by a
   consensus benchmark. Seventy percent go to the highest reputations;
   thirty percent are drawn by a verifiable lottery among the rest, one ticket per verified
   operator. Stake plays no part in the ranking.

5. **Distribution.** Active, compliant validators in the consensus set with positive Empirical
   Points share the epoch issuance pool equally. Fees follow actual consensus power in the
   previous commit, independently of this gate. Power derives from capped stake and reputation
   in selected mode and from stake otherwise. Validators yet to sign since entry face a combined
   power limit. Both streams pay operator commission first and split the rest by stake.

## What keeps it decentralized

PoD applies limits to validators and to the operators behind them.

- No validator holds more than **2%** of bonded stake.
- No real-world operator holds more than **5%**, more than **two seats**, or more than **one
  lottery ticket** — however many nodes it runs.
- Above a global cap, new stake **waits in a queue**.
- A delegator splits across at most three validators, and overflow is routed away from
  concentration, toward smaller validators with room and a good record.

In simulation, the two-seat limit alone took a modelled attacker's maximum voting power from
53.8% to 3.2%.

Compliance is a gate, not a score — fail it and you are out, whatever else you signal. Energy
sourcing is recorded and published but carries no economic weight: every version that paid for
it was shown to invite paying for the certificate instead of the energy.

## The SCN token

| | |
|---|---|
| Supply ceiling | **21,000,000 SCN** — a constant in the code, checked before every mint |
| Who can mint | exactly one module; the standard inflation module is not in the application |
| Emission | a security budget: 15% of bonded stake per year, bounded to 0.5–0.75% of supply — about 238 SCN per day at the current network snapshot |
| Transaction fees | distributed separately each block and offset issuance. Minting stops when fees and carry cover the epoch target |
| Precision | 8 decimals; base unit `nscn` |

The project's community holds an earlier token on the Base network today. After MainNet its
balances convert into SCN stake, under a rule published before genesis.

## Security

- **Double-signing** costs 10% of stake and a permanent ban of the key.
- **Ordinary downtime** carries no stake slash. Falling below the signing minimum suspends
  the validator, freezes reputation and stops participation rewards.
- **Cartels** are addressed first by attestation — every validator is linked to a verified
  operator before it can be selected — and second by a detector that can quarantine but never
  slash on its own.
- **Runtime invariants** halt the chain rather than let its accounting silently diverge.
- Governance is **bounded**: no vote can raise the supply ceiling, add a mint path, shorten the
  50-day return of an exiting validator's self-bond, override slashing or clear a ban.

## Where it stands

**On the public developer network** the four protocol modules run alongside stake limits,
delegation routing, the entity registry, the participation gate, the single mint path, supply
ceiling, security budget and runtime checks. An explorer, scoreboard and API expose the data.

**S11 in progress (v0.12.0).** The release adds three-signal scoring, seat selection by reputation
and lottery, commission bounds and exit at epoch boundaries.

**Next:** a public testnet, a consensus benchmark and an external audit. Real payouts follow the
audit, not precede it.

**Behind the numbers:** a programme of executed simulations — nineteen studies, every one
stating what it does not show.

## Get involved

The developer network is public — `explorer.saicon.world`, `api.saicon.world`,
`rpc.saicon.world`, chain `saicon-devnet-1`. Any Cosmos wallet connects. The DevNet is open to
outside operators; the public testnet follows.
