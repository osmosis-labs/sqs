<!--
Guiding Principles:

Changelogs are for humans, not machines.
There should be an entry for every single version.
The same types of changes should be grouped.
Versions and sections should be linkable.
The latest version comes first.
The release date of each version is displayed.
Mention whether you follow Semantic Versioning.

Usage:

Change log entries are to be added to the Unreleased section under the
appropriate stanza (see below). Each entry should ideally include a tag and
the Github issue reference in the following format:

* (<tag>) \#<issue-number> message

The issue numbers will later be link-ified during the release process so you do
not have to worry about including a link manually, but you can if you wish.

Types of changes (Stanzas):

"Features" for new features.
"Improvements" for changes in existing functionality.
"Deprecated" for soon-to-be removed features.
"Bug Fixes" for any bug fixes.
"Client Breaking" for breaking CLI commands and REST routes used by end-users.
"API Breaking" for breaking exported APIs used by developers building on SDK.
"State Machine Breaking" for any changes that result in a different AppState
given same genesisState and txList.
Ref: https://keepachangelog.com/en/1.0.0/
-->

# Changelog

## v33.0.0

Builds against the osmosis v33 module (`github.com/osmosis-labs/osmosis/v33`, `v33.0.0`, with osmomath and osmoutils v0.0.20) and Go 1.27.4, for the osmosis-1 upgrade to v33 at height 78,391,000.

### Features

- #776 | Quotes never pay out a denom listed in `router.excluded-out-denoms`, at the last hop or an intermediate one, including custom direct quotes. The denom can still be swapped in, and chain pricing still prices it. The default lists native WBTC, retired on osmosis-1 at the v33 upgrade

### Improvements

- #777 | Faster candidate route search, concentrated liquidity swaps, quote splits and liquidity pricing. Candidate route searches and concentrated swaps on mainnet pools match the previous implementation in parity tests
- #779, #774 | Move from the osmosis v31 module to v33, through v32
- #775 | Patch vulnerable Go toolchain and dependencies (Go 1.27.2 to 1.27.4)
- #778 | Fix the request examples in the README

## v32.4.0

### Bug Fixes

- SQS refuses, once, a first block after start-up that does not carry all pools. The node sends all pools only on its own start-up or after a failed block, so an SQS restarted between two blocks got only the changed pools: every other pool was missing, the first block pricing never ran, and `/router/quote` answered with 404 "no candidate routes found". The refusal makes the node send all pools with the next block
- The first block's synchronous pricing run prices without `worker-min-pool-liquidity-cap`, since no pool has a liquidity cap yet; the first block's background run, queued after the search data is recomputed from the new caps, keeps the floor
- The pool liquidity pricer also prices the newer version of a pool that a later block stored while it was pricing. Since #738 it only set the cap on the version it had read, so that version's cap was lost
- Pool liquidity caps no longer drop to zero when a block's pricing run misses a denom: the denom is priced at its last known price, if it is at most one hour old. Since #741 the pricing worker no longer falls back to CoinGecko, so a missing price set the caps of the denom's pools to zero, which dropped them below the pricing floor and kept the denom unpriced: after a restart, caps were set and then reset to zero. New counter `sqs_pool_liquidity_last_known_price_total`
- A block that changed no pool no longer sets every pool's liquidity cap to zero. Since #759 the pool liquidity pricer passed a nil pool ID filter for such a block, which the pools use case read as "no filter": every pool was repriced with the prices of a block that priced none of them. This is what reset the caps after a restart in v32.3.0; the last known price above only hid it for an hour. The pricer now skips a block without pools, and `WithPoolIDFilter` selects no pool for a nil list, as for an empty one
- The pool liquidity pricer does not keep the prices of the first block's synchronous pricing run as last known prices. That run prices without `worker-min-pool-liquidity-cap`, so a price can come from a pool with almost no liquidity, and the floored run that follows could not replace the price of a denom it does not price

## v32.3.0

### Client Breaking

Requests that exceed the new bounds are rejected with 400. Response shapes are unchanged.

- #756 | `/pools` accepts at most 500 pool IDs across `IDs` and `filter[ID]`, 500 in `filter[ID][not_in]`, 16 pool types and 16 incentive types. `/tokens/metadata`, `/tokens/prices` and `/tokens/pool-metadata` accept at most 500 denoms, and repeated denoms are deduplicated
- #755 | `/router/custom-direct-quote` accepts at most 16 hops. `simulationSlippageTolerance` on `/router/quote` must be at most 2 and at most 32 characters long
- #757 | `/passthrough/portfolio-assets/{address}` returns 400 for an empty or invalid bech32 address (an empty address returned 500 before), and the request is bounded to 30s

### Features

- #767 | `/passthrough/portfolio-assets/{address}` adds an `in-orders` category with the funds held in the address's orderbook limit orders: the unfilled part in the asset the order was placed with, plus the filled but unclaimed part in the asset it fills into. The output is before the claim bounty and maker fee. If an orderbook or order cannot be read, the category is marked best effort
- #740 | Report the quote denom's peg against US dollars: `/router/quote` carries an optional `quote_usd_peg`, and `/tokens/prices?includeQuoteUsdPeg=true` wraps the response as `{"prices": ..., "quote_usd_peg": ...}`. Configured under `pricing.quote-usd-peg`, off by default; enabling it requires `coingecko-quote-currency` `usd`
- #735 | The router skips paused transmuters and refuses swaps that a transmuter's corrupted denoms would block. A quote refused by a transmuter (paused, or a corrupted denom) returns 422 rather than 500

### Improvements

- #768 | `/pools` and the concentrated pool ticks endpoint write their JSON straight to the connection, and `/pools` caches each pool's serialized form, which cuts allocations and GC pressure on the read path. Response bodies are unchanged
- #763 | Portfolio assets fetch the chain queries concurrently and price all categories with one batched call. If the batch fails, the denoms are priced one by one, so a denom that cannot be priced marks only the categories holding it as best effort
- #752 | Candidate route search reuses its nodes slice and drops a redundant queue
- #758, #759, #761, #762 | Remove `domain/pipeline`, stdlib wrappers, the chain registry actor loop and the fillbot context subpackages
- #760 | Remove dead, skipped and duplicate tests

### Bug Fixes

- #764 | `pricing.coingecko-url` defaults to the public CoinGecko API (`api.coingecko.com`) instead of the Osmosis proxy, which now only answers Osmosis infrastructure. Deployments that set the URL explicitly are unaffected
- #741 | Pricing no longer trusts the CoinGecko fallback for token variants, liquidity caps and fee tokens, a refresh no longer replaces a newer CoinGecko price with an older one, and a preview token no longer takes a shared CoinGecko id from the listed token
- #751 | One pricing update runs at a time, and blocks that arrive meanwhile are merged into the next one
- #738 | Pricing no longer stores an older pool over one a later block stored meanwhile
- #732 | Splits drop only the legs that overdraw a shared transmuter
- #733 | Exact out splits keep partial-capacity routes
- #736 | The healthcheck fails while the initial orderbook ticks are not loaded, no longer reports a lag when the store is ahead of the status node, and ingest panics are recovered
- #754 | Cache entries are bounded and the order-of-magnitude computation is iterative
- #757 | OTEL spans carry only allowlisted query parameters

## v32.2.0

### Features

- #737 | Check `/router/quote` responses against the chain pricer's reference price, with CoinGecko as a second opinion: a quote that deviates more than the threshold carries `deviation_warning`, and dust quotes can be refused. Configured under `router.quote-reference-check`, off by default
- #743 | `/trades` and `/trades/aggregates` report `coverage_since`, the oldest block ingested since start-up, so clients can tell when a window is partial, along with priced trade counts

### Improvements

- #747 | Encode and decode JSON with `encoding/json/v2` and stream numeric values in HTTP responses; `/pools` keeps its previous bytes
- #748 | Audit fixes: panics in background goroutines are contained and logged, the cache sweeps expired entries, cached orders are indexed by owner, the spot price error metric is exported, and dead code, tests and make targets are removed

### Bug Fixes

- #746 | Request errors (unknown pool, no route, a swap the pools cannot fill) return 4xx instead of 500, the gas estimate is kept when the base fee is included, and the `/tokens/usd-price-test` endpoint is removed
- #744 | Generalized CosmWasm routes are marked per route, and exact out quotes through them are refused
- #748 | Ingest no longer stalls after a first block fails, `/pools` filters and sorts no longer panic on pools without a liquidity cap, multi-field sorting and unsorted pagination are stable, each direction of a pricing pair has its own cache key, and `logger-level` takes effect
- #739 | When the ingest queue is full, a new block is merged into the newest queued block instead of being dropped
- #742 | Exact gamm exit maths in passthrough, and unlocking shares are no longer counted twice
- #734 | Exact out custom direct quotes check excluded pools

## v32.1.1

### Bug Fixes

- #731 | Reload orderbooks whose ticks or orders failed to load

## v32.1.0

### Improvements

- #726 | Coingecko fallback prices are refreshed in bulk every `pricing.coingecko-refresh-interval-ms` (default 5 minutes) instead of one id per request each minute, and ids Coingecko has no price for are not re-requested for 10 minutes; a price is never served more than the interval plus 20% after it was fetched
- #727 | Coingecko fallback prices are kept through a 429 and through an answer that leaves out a priced id, instead of being dropped (for the backoff and for 10 minutes respectively), a refresh cut short by a 429 resumes from the chunk it held back once the backoff ends, a 429 without a usable `Retry-After` backs off for 10 seconds rather than retrying at once, and the bulk refresh is timed from the start of the previous cycle so short intervals no longer let prices expire between refreshes
- #730 | Coingecko fallback prices are served from a snapshot that a background loop refreshes for every asset list id each `pricing.coingecko-refresh-interval-ms`, so a lookup never waits on Coingecko; the loop pauses after an hour without a lookup and resumes on the next one (`sqs_pricing_coingecko_idle`), and Coingecko can no longer be configured as `pricing.default-source`, only as the fallback of chain pricing

## v32.0.0

### Features

- #720 | Backfill trades from the blocks the node keeps at startup (`trades.backfill-blocks`), so a restart does not empty the trade store, with backfilled trades valued in USD at their time

## v31.0.0

Builds against the osmosis v31 module (`github.com/osmosis-labs/osmosis/v31`, `v31.0.3`) and Go 1.27.2. Release images are published to `ghcr.io/osmosis-labs/sqs` instead of Docker Hub.

### Breaking

- #716 | Move to the osmosis v31 module and patch vulnerable dependencies (grpc, echo, otel, x/net)
- #717 | Publish container images to GitHub Container Registry
- #709 | Gate the pprof and state dump endpoints behind config, off by default, and mask OTEL settings in `/config`

### Features

- #708 | Ingest swap and orderbook trades, and add `/trades/list` and `/trades/aggregates`
- #693 | True exact-out (in-given-out) routing
- #696 | Orderbook depth endpoint (`/passthrough/orderbook-ticks`)
- #701 | Exclude configured pool IDs from routing and pricing (`router.excluded-pool-ids`)

### Bug Fixes

- #721 | Log tokens no pricing source has a price for (no route, or no Coingecko price) as warnings counted in `sqs_pricing_unpriced_total`, so `sqs_pricing_errors_total` counts only pricing failures
- #719 | Read trade tx results from the tx index when the node keeps no block results (`discard_abci_responses`)
- #714 | Search candidate routes at a reference amount and at the quote's size, so a large quote no longer prunes the deep pools for later quotes
- #713 | Leave invalid denoms out of a `/tokens/prices` batch instead of failing it
- #712 | Stop price work for requests that were abandoned or timed out
- #715 | Keep pool fee and APR data through Numia failures
- #710 | Bound the candidate route search and cache failed chain prices
- #711 | Process blocks in order and stop racing on the liquidity map
- #707 | Unknown price impact, per-hop exact-in taker fees and router maths fixes
- #703 | True exact-out for pinned-pool quotes and alloyed transmuters
- #706 | Prune drained liquidity, demote drained canonical orderbooks and replace tick sets
- #705 | Validate quote amounts, recover panics, bound timeouts and fix shutdown
- #704 | Stop serving failed, stale and dust-pool token prices as valid
- #694 | Repoint USDC quote denom constants to allUSDC
- #702 | Exit non-zero when the OTEL tracer fails to initialize
- #683 | Retry Numia APR queries
- #686 | Handle errors in dynamic split route calculations
- #684 | Copy the PriceInfo field in exact-out quote results
- #682 | Prefer alloyed routes

### Improvements

- #698 | Go 1.27.1
- #699 | Apply go fix modernizations
- #700 | Remove unreachable code
- #695 | Upgrade the Mergify configuration
- #687, #688 | Remove the SonarCloud integration from CI

## v28.3.12

- #680 - CHAIN-1116 | Update pool search `maxSearchQueryLength`

## v28.3.11

- #676 - BE-751 | Include token metadata into quote response

## v28.3.10

- #674 - BE-779 | Fix e2e tests
- #673 - BE-768 | Exclude orderbooks from global token price computation
- #671 - BE-654 | Add liquidity cap for each routable pool in the quote and sum
- #670 - BE-766 | Implement state dump/load for Ingest usecase
- #669 - BE-755 | Timeout handling connecting to Tendermint

## v28.3.9

- #666 - BE-749 | Fix pricing latencies regression
- #665 - BE-753 | Implement running SQS from dumped state files
- #664 - BE-752 | Bump max ingest message size

## v28.3.8

- #661 - BE-750 | Fix out amount overflow for Balancer pools
- #660 - BE-749 | Address pricing computation latency regression

## v28.3.7

- #658 - BE-748 | Migrate from big.Float to float64 for balancer pools
- #657 - BE-745 | Optimize balancer pool
- #656 - BE-737 | Fix edge case in a router encountering imbalanced pools
- #655 - BE-742 | Optimize CalculateTokenOutByTokenIn for balancer pool
- #654 - BE-741 | Parallelize calls to CalculateTokenOutByTokenIn for routes

## v28.3.6

- #651 - BE-719 | Fix race conditions for PoolWrapper

## v28.3.5

- #648 - BE-729 | Disable route cache by default
- #647 - BE-727 | Fix missing coinbase/rosetta-sdk-go/types dependency
- #646 - BE-724 | Fix spot price calculation for orderbooks

## v28.3.4

- #641 - BE-723 | Edge case fix for pool liquidity
- #643 - BE-723 | Fix 0 liquidity pools for candidate routes

## v28.3.3

- #622 - feat: orderbook orders cache plugin

## v28.3.2

- #638 - BE-714 | Fix candidate_routes_compute_duration gauge call

## v28.3.1

- #637 - BE-714 | Optimize route finding algorithm

## v28.3.0

- Remove dependency on keyring, wire in CosmosSigner and grab private key from SQS_PRIVATE_KEY environment variable.
- #632 - BE-697 | Increase max routes for pricing worker
- #633 - BE-707 | Skip processing quote requests when system is not healthy 

## v28.2.0

- #609 - BE-682 | Set isBestEffort when there are no orderbooks in the system to process
- #608 - BE-682 | Set isBestEffort on error processing orderbook active orders

## v28.1.0

- #599 - Decouple Node releases from SQS

## v28.0.0

- #598 - Fixed claimbot panics due nil routerrepo.RouterRepository in txGasCalulator

## v27.2.0

- #593 - Add denoms filter for /pools endpoint

## v27.1.0

- #553 - Add pagination + sorting + query filtering support for /pools endpoint 

## v26.2.0

- #554 - [FIX] Add missing checks for transmuter's limiter 
- #548 - Return base fee in /quote regardless of simulation success.
- #547 - Add /quote simulation for "out given in" single routes.
- #526 - Refactor gas estimation APIs
- #524 - Claimbot

## v26.1.0

e42b32bc SQS-412 | Active Orders Query: SSE (#518)

## v26.0.1

0c663b7f SQS-417 | Fix orderbook order Quantity parsing (#519)

## v26.0.0

- ee288006 Uni-directional taker fee (#510)
- 2a657033 Fix orderbook ProcessPool panic (#498)

## v25.18.0

- 10b84b4c Fix sqsdomain package version (#508)
- ec649caa SQS-375 | Unit test createFormattedLimitOrder (#492)
- 142faa74 Fix: Orderbook ProcessPool panic (#497)
- f1efd83f feat: improve test stability by optional pricing source (#490)
- 4133a718 fix: rename tenderming to tendermint (#488)

## v25.17.0
- 4f5b8b81 chore: active orders observability TODOs (#469)

## v25.16.0

- Move active orders query to the passthrough use case

## v25.15.0

- Add query for active orders in the orderbook

## v25.14.0

- Fix bug withe duplicate metrics registration.

## v25.13.2

- Reduce metrics cardinality, removing labels for coingecko cache metrics.

## v25.13.1

- Fix `/config` query bug for chain handler use case returning the default that is overriden by CoinGecko pricing source.

## v25.13.0

- Reduce metrics cardinality, removing labels for most cases.
- Define sane config defaults, allowing the ability to override them via a config file or environment variables (backwards compatible).
- Remove unused `debug` config and flag.


## v25.12.0

- Add router and candidate route search options to disable route cache

## v25.11.0

- Fix concurrency bug in data fetcher prefetching.
- Fix error response status codes in /quote and /custom-direct-quote

## v25.10.0

- Orderbook plugin
- Change tick iteration exit condition in CL in orderbook from zero to smallest Dec (18 decimals).
- Add rounding direction to the order book
- Fix bug in skipping Numia API response errors
- Ingest tracing
- Fix `/tokens/metadata` query for multiple `chainDenom`
- Fix multi-hop /custom-direct-quote bug
- Apply taker fee and spread factor for fill bot amount estimation
- Reduce fill bot slippage bound by one ulp
- Fallback to filling each message individually.
- Active orders query

## v25.9.0

- Add staking rewards to the unclaimed rewards and total assets categories of the /portfolio-assets query
- Implement with_market_incentives query param for `/pools` that formats fees and APRs data on pools.

## v25.8.1

- Bump sqsdomain

## 25.8.0 (broken dependency)

- Remove sqs_requests_total and sqs_request_duration_seconds metrics
- Numia Pools APR fetcher, associated configs and wiring
- Timeseries pool fees fetcher, associated configs and wiring
- Fix alloyed overflow bug
- Alloyed rate limiter boilerplate in sqsdomain
- Add rate limiter to alloyed pools

Chain compatibility: v25.x-c775cee7-1722825184

## 25.7.0

- Fix bug with filters n /pools API

Chain compatibility: v25.x-c8140e68-1722532245

## 25.6.0

- Mitigate the alloy rebalancing router breakage by invalidating route cache if all routes fail and ordering denoms by balances.
- Prioritize canonical orderbook in router and caches
- Add liquidity filter to pools query
- Fix bug applying invalid pool liquidity filter in the liquidity pricing pipeline.
- In given out /router/quite refactor

Chain compatibility: v25.x-c8140e68-1722532245

## v25.5.0

- Switch quotes onto new candidate routes system

## v25.4.1

- Resolve goroutine leak stemming from creating a grpc connection for every cosmwasm pool in route. Share one connection.

## v25.4.0

- Remove spread factor from fee as it is included in the price impact
- Format contract address in canonical orderbook endpoints

## v25.3.2

- Fix telemetry issues around coingecko pricing source

## v25.3.1

- Fix goroutine leak in worker pool for prices

## v25.3.0

- Worker pool abstraction implementation & tests
- Switch prices to worker pool and remove concurrency for quotes since we support only one quote denom atm.
- Switch ingest block processing system to rely on worker pool with 2 block processing workers.
- Wait for cold-start (first block) to be processed before starting the next block to avoid overloading the system.
- Create a separate simple router usecase to be used in pricing and avoid mixing up configs and caches.
- [Q3] Auto-update asset list at regular intervals, added `update-assets-height-interval` config
- Switched to GRPC gateway from Tendermint RPC. `grpc-tendermint-rpc-endpoint` config for Tendermint RPC. `grpc-gateway-endpoint` for GRPC gateway.
- Added config for orderbook code id `pools.orderbook-code-ids`
- Move pricing logic to the dynamic min liquidity filter configuration
- Implement candidate route optimization for the pricing

Chain compatibility: `osmolabs/osmosis-dev:v25.x-49e8ee9`

## v25.2.0

- Fix bug with allUSDT swaps resulting in extreme price impact due to config and filtering issues.
- Fix bug of overapplying quote denom scaling factor in pool liquidity pricer.
- Pool liquidity capitalization
- Make alloyed transmuter pools receive more rank in routing

Chain compatibility: `osmolabs/osmosis-dev:v25.x-a1bf5551-1718937537`

## v25.1.1

- Add fault tolerance in candidate route conversion when pools are breaking.
- Hotfix for Alloyed pool swaps failing due to not having LP share in balances. 

## v25.1.0

- [SQS-Routing] API to force quote over a given route

## v25.0.0

- Create a config for pricing worker min liquidity capitalization and set it to 5 USD by default.
- [Dynamic Min Liquidity] new ingester methods for acquiring necessary metadata.
- bugfix: PoolWrapper Validate panic
- SQS: Fix /version endpoint and let it work in containers
- Alloyed pool support

**Note**: we jumped major versions from v19 to v26 to be compatible with the chain.

## v0.19.1

- Record errors with OpenTelemetry.

## v0.19.0

- Ingester data transformations for dynamic min liquidity.
- Optimize dynamic splits by caching repeated calls within callback.
- Remove queue from pricing worker
- Return single route quote if split quote fails
- CoinGecko pricing source support
- Flight recording of slow requests and dependency updates
- Consistently rename min liqudity filter across pool models & configs to min pool liquidity capitalization (cap)
- Validate token in and out in /router quote endpoints to ensure that they are not equal to each other & clean up tokens/prices
- Hack to fallback to precision of 18 when estimating spot price for Astroport pools via quotes.

## 0.18.5

- Asset list V2 integration

## 0.18.4

-   Reduce cardinality of duration metrics
-   Clean up chain pricing
-   Charge taker fee for transmuter pools

## v0.17.11 & 0.18.3

-   Fix Astroport PCL spot price bug - failure to utilize token out denom for quote estimate in edge cases
-   Fix pricing bug where we would incorrectly apply scaling factor to the price
    that is already correctly scaled when computing the price using the alternative (quote-based) method.

## v0.17.10

-   /config-private endpoint, mask OTEL config in /config endpoint

## v0.17.9

Fixes for pricing cache and min liquidity param

## v0.17.8

-   Rebuild image from new dockerfile

## v0.17.7

-   Custom sample rate config

## v0.17.5

-   Propagate --host CLI config for Sentry

## v0.17.4

-   Cache no candidate or ranked routes

## v0.17.3

-   Skip pool filtering if min osmo liquidity is zero

## v0.17.2

-   Fix bug with max split routes parameter

## v0.17.0

-   Pricing ingest worker
-   Remove support for unlisted tokens in the router and for prices
-   Healthcheck observes price updates
-   Never expire cache for USDC prices as they are computed in the background on every block where update occurred

## v0.16.0

-   Pricing options; pricing source wiring at the app level
-   Router options; remove GetOptimalQuoteFromConfig API.
-   Fetch only required taker fees instead of all.
-   Pre-allocate buffers in GetCandidateRoutes
-   Unsafe cast in GetCandidateRoutes for performance
-   Use slice instead of map in GetCandidateRoutes for performance
-   More performance tricks in GetCandidateRoutes
-   Cache zero routes for lower TTL if none found between token A and B
-   Validate chain denom parameters in /quote and /routes and /prices

## v0.15.0

-   Sentry CORS config
-   v24 import paths
-   Speedup for Order of Magnitude
-   Remove redundant allocations
-   LRU cache for tick to sqrt price

## v0.14.5

Add CORS header for Sentry

## v0.14.4

Nanosecond block process duration metric

## v0.14.3

Register ingest Prometheus metrics.

## v0.14.2

Expose port 50052 on Docker image

## v0.14.1

Sentry tracing config for /router/quote

## v0.14.0

ADR-006 stage 2 - GRPC Ingest Refactor

## v0.13.2

Revert Astroport spot price hot fix.
https://wallet.keplr.app/chains/osmosis/proposals/762

## v0.13.1

-   [#160](https://github.com/osmosis-labs/sqs/pull/160) Custom sampling rate per endpoint.

## v0.13.0

-   [#158](https://github.com/osmosis-labs/sqs/pull/158) Integrate Sentry & add new configs.

## v0.12.0

-   [#143](https://github.com/osmosis-labs/sqs/pull/143) light clean ups from the data ingest refactor.
-   [#148](https://github.com/osmosis-labs/sqs/pull/148) white whale switch of base and quote denoms in spot price.
-   [#147](https://github.com/osmosis-labs/sqs/pull/147) GRPC ingester config, code gen and wiring.

## v0.11.1

Attempt transmuter fix

## v0.11.0

Fix excessive price impact bug.

## v0.10.0

-   [#108](https://github.com/osmosis-labs/sqs/pull/107) Add code id (omitempty) to /quote route response
-   [#107](https://github.com/osmosis-labs/sqs/pull/107) Invert spot price in quotes. Break quote API

## v0.9.1

Hot fix for white whale base quote confusion

## v0.9.0

-   Support all asset list v1 tokens
-   Use spot price in pricing

## v0.8.4

Hot fix for astroport PCL base quote confusion

## v0.8.3

Fix for CW pools filtering

## v0.8.2

Do not error on spot price error in results, return zero instead.

## v0.8.1

Deprioritize non-transmuter pools

Fixes cosmwasm pools config issue where unsupported pools were getting into the router and breaking it.

## v0.7.3

Fixes cosmwasm pools config issue where unsupported pools were getting into the router and breaking it.

## v0.7.2

-   [#100](https://github.com/osmosis-labs/sqs/pull/100) Format in over out spot price in quotes.

## v0.7.0

-   [#99](https://github.com/osmosis-labs/sqs/pull/99) Move candidate routes cache out of Redis. Remove route overwrite

Various performance improvement optimizations.

## v0.6.0

-   [#85](https://github.com/osmosis-labs/sqs/pull/85) /tokens/prices endpoint

## v0.5.0

Human readable denom params in router

-   [#84](https://github.com/osmosis-labs/sqs/pull/84) enable swagger
-   [#83](https://github.com/osmosis-labs/sqs/pull/83) /tokens/metadata/:denom endpoint

## v0.4.0

-   [#81](https://github.com/osmosis-labs/osmosis/pull/81) Add support for single quotes as param in /quote.
-   Rename import paths to v23
-   Change Osmosis dependency to point to v23.x branch

## v0.3.0

## v0.2.2

## v0.2.1

-   [#76](https://github.com/osmosis-labs/osmosis/pull/76) Keep `/pools` endpoint only, allowing the IDs parameter

## v0.2.0

-   [#75](https://github.com/osmosis-labs/osmosis/pull/75) Break /pools/all and introduce /pools?IDs

## v0.1.3

-   [#52](https://github.com/osmosis-labs/osmosis/pull/52) Fix key separator issue breaking tokenfactory denoms.
-   [#53](https://github.com/osmosis-labs/osmosis/pull/53) Fix /version query
-   [#54](https://github.com/osmosis-labs/osmosis/pull/54) Return all paramters from /config (as opposed to just router config)
-   [#64](https://github.com/osmosis-labs/osmosis/pull/64) refactor: GetTakerFee by pool ID - avoid getting all taker fees

## v0.1.2

-   [#46](https://github.com/osmosis-labs/osmosis/pull/46) Various fixes around cosmwasm pool implementation after testing Astroport PCL on testnet.

## v0.1.1

-   [#45](https://github.com/osmosis-labs/osmosis/pull/45) Fix build issue by updating sqsdomain dep.
    Update config value.

## v0.1.0

-   [#43](https://github.com/osmosis-labs/osmosis/pull/43) Implement generalized CosmWasm pools into router that interact with the chain for computing quotes. Expose spot price by pool ID API.
