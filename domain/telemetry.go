package domain

import "github.com/prometheus/client_golang/prometheus"

// Label names shared by the route cache metrics.
const (
	routeLabel     = "route"
	cacheTypeLabel = "cache_type"
)

// CoingeckoTriggerLabel says what sent a Coingecko request: a lookup that missed the cache
// (CoingeckoTriggerOnDemand) or the periodic bulk refresh (CoingeckoTriggerRefresh).
const (
	coingeckoTriggerLabel    = "trigger"
	CoingeckoTriggerOnDemand = "on_demand"
	CoingeckoTriggerRefresh  = "refresh"
)

var (
	// sqs_ingest_usecase_process_block_height
	//
	// counter that measures the height of a block being processed in ingest usecase
	//
	// Has the following labels:
	// * height - the height of the block being processed
	SQSIngestUsecaseProcessBlockHeightMetricName = "sqs_ingest_usecase_process_block_height"

	// sqs_ingest_usecase_process_block_duration
	//
	// gauge that measures the duration of processing a block in milliseconds in ingest usecase
	//
	// Has the following labels:
	// * height - the height of the block being processed
	SQSIngestUsecaseProcessBlockDurationMetricName = "sqs_ingest_usecase_process_block_duration"

	// sqs_ingest_usecase_process_orderbook_pool_error_total
	//
	// counter that measures the number of errors that occur during processing an orderbook pool in ingest usecase
	//
	// Has the following labels:
	// * err - the error message occurred
	// * pool_id - the indentifier of the pool being processed
	SQSIngestUsecaseProcessOrderbookPoolErrorMetricName = "sqs_ingest_usecase_process_orderbook_pool_error_total"

	// sqs_ingest_usecase_orderbooks_without_ticks
	//
	// gauge of the orderbook pools whose ticks have not been stored yet; their orders are left out of active orders
	SQSIngestUsecaseOrderbooksWithoutTicksMetricName = "sqs_ingest_usecase_orderbooks_without_ticks"

	// sqs_ingest_usecase_process_block_error
	//
	// counter that measures the number of errors that occur during processing a block in ingest usecase
	//
	// Has the following labels:
	// * err - the error message occurred
	// * height - the height of the block being processed
	SQSIngestUsecaseProcessBlockErrorMetricName = "sqs_ingest_usecase_process_block_error_total"

	// sqs_ingest_handler_coalesced_blocks_total
	//
	// counter that measures the number of blocks merged into the newest queued block
	// because the ingest queue was full
	SQSIngestHandlerCoalescedBlocksMetricName = "sqs_ingest_handler_coalesced_blocks_total"

	// sqs_pricing_worker_coalesced_updates_total
	//
	// counter that measures the number of block price updates merged into the
	// update already waiting, because a pricing run was still in progress
	SQSPricingWorkerCoalescedUpdatesMetricName = "sqs_pricing_worker_coalesced_updates_total"

	// sqs_pool_liquidity_last_known_price_total
	//
	// counter that measures the number of times a pool liquidity cap used a denom's last known
	// price, because the pricing run of the block had no price for it
	SQSPoolLiquidityLastKnownPriceMetricName = "sqs_pool_liquidity_last_known_price_total"

	// sqs_ingest_usecase_parse_pool_error_total
	//
	// counter that measures the number of errors that occur during pool parsing in ingest usecase
	//
	// Has the following labels:
	// * err - the error message occurred
	SQSIngestUsecaseParsePoolErrorMetricName = "sqs_ingest_usecase_parse_pool_error_total"

	// sqs_ingest_usecase_panic_recovered_total
	//
	// counter that measures the panics recovered during ingest instead of crashing the process
	//
	// Has the following labels:
	// * stage - where the panic was recovered: parse_pool, orderbook_ticks or end_block_plugin
	SQSIngestUsecasePanicRecoveredMetricName = "sqs_ingest_usecase_panic_recovered_total"

	// sqs_pricing_worker_compute_error_counter
	//
	// counter that measures the number of errors that occur during pricing worker computation
	//
	// Has the following labels:
	// * height - the height of the block being processed
	SQSPricingWorkerComputeErrorCounterMetricName = "sqs_pricing_worker_compute_error_total"

	// sqs_pricing_worker_compute_duration
	//
	// gauge that tracks duration of pricing worker computation
	SQSPricingWorkerComputeDurationMetricName = "sqs_pricing_worker_compute_duration"

	// sqs_pool_liq_pricing_worker_compute_duration
	//
	// gauge that tracks duration of pricing worker computation
	SQSPoolLiquidityPricingWorkerComputeDurationMetricName = "sqs_pool_liq_pricing_worker_compute_duration"

	// sqs_update_assets_at_block_height_interval_error_total
	//
	// counter that measures the number of errors that occur during updating assets in ingest usecase
	// Has the following labels:
	// * height - the height of the block being processed
	SQSUpdateAssetsAtHeightIntervalMetricName = "sqs_update_assets_at_block_height_interval_error_total"

	// sqs_pricing_errors_total
	//
	// counter that measures the number of pricing errors
	// Has the following labels:
	// * base - the base asset symbol
	// * quote - the quote asset symbol
	// * err - the error message occurred
	SQSPricingErrorCounterMetricName = "sqs_pricing_errors_total"

	// sqs_pricing_unpriced_total
	//
	// counter that measures the number of prices left out because no pricing source
	// has a price for the token (no route on chain and no Coingecko price), which is
	// expected for illiquid and unlisted tokens. Pricing failures are counted in
	// sqs_pricing_errors_total instead.
	SQSPricingUnpricedCounterMetricName = "sqs_pricing_unpriced_total"

	// sqs_pricing_fallback_total
	//
	// counter that measures the number of fallback from chain pricing source to coingecko
	// Has the following labels:
	// * base - the base asset symbol
	// * quote - the quote asset symbol
	SQSPricingFallbackCounterMetricName = "sqs_pricing_fallback_total"

	// sqs_passthrough_numia_aprs_fetch_error_total
	//
	// counter that measures the number of errors when fetching APRs from Numia in a passthrough module.
	SQSPassthroughNumiaAPRsFetchErrorCounterMetricName = "sqs_passthrough_numia_aprs_fetch_error_total"

	// sqs_passthrough_timeseries_pool_fees_fetch_error_total
	//
	// counter that measures the number of errors when fetching fees from timeseries data stack in a passthrough module.
	SQSPassthroughTimeseriesPoolFeesFetchErrorCounterMetricName = "sqs_passthrough_timeseries_pool_fees_fetch_error_total"

	// sqs_routes_cache_hits_total
	//
	// counter that measures the number of cache hits
	// Has the following labels:
	// * route - the route being processed
	// * cache_type - the type of cache being used
	SQSRoutesCacheHitsCounterMetricName = "sqs_routes_cache_hits_total"

	// sqs_routes_cache_misses_total
	//
	// counter that measures the number of cache misses
	// Has the following labels:
	// * route - the route being processed
	// * cache_type - the type of cache being used
	SQSRoutesCacheMissesCounterMetricName = "sqs_routes_cache_misses_total"

	// sqs_routes_cache_write_total
	//
	// counter that measures the number of cache writes
	// Has the following labels:
	// * route - the route being processed
	// * cache_type - the type of cache being used
	SQSRoutesCacheWritesCounterMetricName = "sqs_routes_cache_write_total"

	// sqs_pricing_cache_hits_total
	//
	// counter that measures the number of pricing cache hits
	SQSPricingCacheHitsCounterMetricName = "sqs_pricing_cache_hits_total"

	// sqs_pricing_cache_misses_total
	//
	// counter that measures the number of pricing cache misses
	SQSPricingCacheMissesCounterMetricName = "sqs_pricing_cache_misses_total"

	// sqs_pricing_truncation_total
	//
	// counter that measures the number of pricing truncation
	SQSPricingTruncationCounterMetricName = "sqs_pricing_truncation_total"

	// sqs_pricing_spot_price_error_total
	//
	// counter that measures the number of spot price errors
	SQSPricingSpotPriceErrorMetricName = "sqs_pricing_spot_price_error_total"

	// sqs_pricing_coingecko_cache_hits_total
	//
	// counter that measures the number of pricing coingecko cache hits
	SQSPricingCoingeckoCacheHitsCounterMetricName = "sqs_pricing_coingecko_cache_hits_total"

	// sqs_pricing_coingecko_cache_misses_total
	//
	// counter that measures the number of pricing coingecko cache misses
	SQSPricingCoingeckoCacheMissesCounterMetricName = "sqs_pricing_coingecko_cache_misses_total"

	// sqs_pricing_coingecko_requests_total
	//
	// counter that measures the number of requests sent to Coingecko, by trigger
	SQSPricingCoingeckoRequestsCounterMetricName = "sqs_pricing_coingecko_requests_total"

	// sqs_pricing_coingecko_requested_ids_total
	//
	// counter that measures the number of Coingecko ids sent across all requests, by trigger
	SQSPricingCoingeckoRequestedIdsCounterMetricName = "sqs_pricing_coingecko_requested_ids_total"

	// sqs_pricing_coingecko_oldest_answer_timestamp_seconds
	//
	// gauge that tracks the unix time at which the request behind the oldest Coingecko answer
	// among the asset list ids started; 0 while any id has never been answered
	SQSPricingCoingeckoOldestAnswerGaugeMetricName = "sqs_pricing_coingecko_oldest_answer_timestamp_seconds"

	// sqs_pricing_coingecko_idle
	//
	// gauge that is 1 while Coingecko refreshes are paused because no price was looked up
	// from Coingecko for an hour, and 0 while they run
	SQSPricingCoingeckoIdleGaugeMetricName = "sqs_pricing_coingecko_idle"

	// sqs_pool_liq_pricing_worker_compute_duration
	//
	// gauge that tracks duration of candidate routes computation
	SQSCandidateRoutesComputeDurationMetricName = "sqs_candidate_routes_compute_duration"

	// sqs_candidate_route_search_capped_total
	//
	// counter that measures the number of candidate route searches that reached the queued path bound
	SQSCandidateRouteSearchCappedMetricName = "sqs_candidate_route_search_capped_total"

	// sqs_quote_reference_check_total
	//
	// counter that measures the outcomes of checking user quotes against the reference price
	//
	// Has the following labels:
	// * outcome - one of ok, warned, refused_dust, skipped_no_price
	SQSQuoteReferenceCheckMetricName = "sqs_quote_reference_check_total"

	// sqs_quote_reference_coingecko_disagreement_total
	//
	// counter that measures how often a denom's chain reference price differed from its cached
	// CoinGecko price by more than the configured margin, so the chain price was not trusted
	SQSQuoteReferenceCoingeckoDisagreementMetricName = "sqs_quote_reference_coingecko_disagreement_total"

	SQSIngestHandlerProcessBlockHeightGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSIngestUsecaseProcessBlockHeightMetricName,
			Help: "counter that measures the height of a block being processed in ingest usecase",
		},
	)

	SQSIngestHandlerProcessBlockDurationGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSIngestUsecaseProcessBlockDurationMetricName,
			Help: "gauge that measures the duration of processing a block in milliseconds in ingest usecase",
		},
	)

	SQSIngestHandlerProcessBlockErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSIngestUsecaseProcessBlockErrorMetricName,
			Help: "counter that measures the number of errors that occur during processing a block in ingest usecase",
		},
	)

	SQSIngestHandlerCoalescedBlocksCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSIngestHandlerCoalescedBlocksMetricName,
			Help: "counter that measures the number of blocks merged into a queued block because the ingest queue was full",
		},
	)

	SQSPricingWorkerCoalescedUpdatesCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingWorkerCoalescedUpdatesMetricName,
			Help: "counter that measures the number of block price updates merged into the waiting update because a pricing run was in progress",
		},
	)

	SQSPoolLiquidityLastKnownPriceCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPoolLiquidityLastKnownPriceMetricName,
			Help: "counter that measures the number of times a pool liquidity cap used a denom's last known price because the block's pricing run had none",
		},
	)

	SQSIngestHandlerProcessOrderbookPoolErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSIngestUsecaseProcessOrderbookPoolErrorMetricName,
			Help: "counter that measures the number of errors that occur during processing an orderbook pool in ingest usecase",
		},
	)

	SQSTransmuterStatusQueryErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: "sqs_transmuter_status_query_error_total",
			Help: "counter that measures the number of failed is_active and get_corrupted_denoms queries to transmuter contracts",
		},
	)

	SQSIngestUsecaseOrderbooksWithoutTicksGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSIngestUsecaseOrderbooksWithoutTicksMetricName,
			Help: "gauge of the orderbook pools whose ticks have not been stored yet",
		},
	)

	SQSIngestUsecasePanicRecoveredCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSIngestUsecasePanicRecoveredMetricName,
			Help: "counter that measures the panics recovered during ingest",
		},
		[]string{"stage"},
	)

	SQSIngestHandlerPoolParseErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSIngestUsecaseParsePoolErrorMetricName,
			Help: "counter that measures the number of errors that occur during pool parsing in ingest usecase",
		},
	)

	SQSPricingWorkerComputeErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingWorkerComputeErrorCounterMetricName,
			Help: "counter that measures the number of errors that occur during pricing worker computation",
		},
	)

	SQSPricingWorkerComputeDurationGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSPricingWorkerComputeDurationMetricName,
			Help: "gauge that tracks duration of pricing worker computation",
		},
	)

	SQSPoolLiquidityPricingWorkerComputeDurationGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSPoolLiquidityPricingWorkerComputeDurationMetricName,
			Help: "gauge that tracks duration of pool liquidity pricing worker computation",
		},
	)

	SQSUpdateAssetsAtHeightIntervalErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSUpdateAssetsAtHeightIntervalMetricName,
			Help: "Update assets at block height interval error when processing block data",
		},
	)

	SQSPricingErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingErrorCounterMetricName,
			Help: "Total number of pricing errors",
		},
	)
	SQSPricingUnpricedCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingUnpricedCounterMetricName,
			Help: "Total number of prices left out because no pricing source has a price for the token",
		},
	)
	SQSPricingFallbackCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingFallbackCounterMetricName,
			Help: "Total number of fallback from chain pricing source to coingecko",
		},
	)

	SQSPassthroughNumiaAPRsFetchErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPassthroughNumiaAPRsFetchErrorCounterMetricName,
			Help: "Total number of errors when fetching APRs from Numia in a passthrough module.",
		},
	)

	SQSPassthroughTimeseriesPoolFeesFetchErrorCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPassthroughTimeseriesPoolFeesFetchErrorCounterMetricName,
			Help: "Total number of errors when fetching pool fees from timeseries in a passthrough module.",
		},
	)

	SQSRoutesCacheHitsCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSRoutesCacheHitsCounterMetricName,
			Help: "Total number of cache hits",
		},
		[]string{routeLabel, cacheTypeLabel},
	)

	SQSRoutesCacheMissesCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSRoutesCacheMissesCounterMetricName,
			Help: "Total number of cache misses",
		},
		[]string{routeLabel, cacheTypeLabel},
	)

	SQSRoutesCacheWritesCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSRoutesCacheWritesCounterMetricName,
			Help: "Total number of cache writes",
		},
		[]string{routeLabel, cacheTypeLabel},
	)

	SQSPricingCacheHitsCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingCacheHitsCounterMetricName,
			Help: "Total number of pricing cache hits",
		},
	)
	SQSPricingCacheMissesCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingCacheMissesCounterMetricName,
			Help: "Total number of pricing cache misses",
		},
	)

	SQSPricingTruncationCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingTruncationCounterMetricName,
			Help: "Total number of price truncations in intermediary calculations",
		},
	)

	SQSPricingSpotPriceError = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingSpotPriceErrorMetricName,
			Help: "Total number of spot price errors in pricing",
		},
	)

	SQSPricingCoingeckoCacheHitsCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingCoingeckoCacheHitsCounterMetricName,
			Help: "Total number of pricing coingecko cache hits",
		},
	)

	SQSPricingCoingeckoCacheMissesCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSPricingCoingeckoCacheMissesCounterMetricName,
			Help: "Total number of pricing coingecko cache misses",
		},
	)

	SQSPricingCoingeckoRequestsCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSPricingCoingeckoRequestsCounterMetricName,
			Help: "Total number of requests sent to Coingecko",
		},
		[]string{coingeckoTriggerLabel},
	)

	SQSPricingCoingeckoRequestedIdsCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSPricingCoingeckoRequestedIdsCounterMetricName,
			Help: "Total number of Coingecko ids sent across all requests",
		},
		[]string{coingeckoTriggerLabel},
	)

	SQSPricingCoingeckoOldestAnswerGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSPricingCoingeckoOldestAnswerGaugeMetricName,
			Help: "Unix time at which the request behind the oldest Coingecko answer among the asset list ids started; 0 while any id has never been answered",
		},
	)

	SQSPricingCoingeckoIdleGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSPricingCoingeckoIdleGaugeMetricName,
			Help: "1 while Coingecko refreshes are paused because no price was looked up from Coingecko for an hour, 0 while they run",
		},
	)

	SQSCandidateRoutesComputeDurationGauge = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: SQSCandidateRoutesComputeDurationMetricName,
			Help: "gauge that tracks duration of candidate routes computation",
		},
	)

	SQSCandidateRouteSearchCappedCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSCandidateRouteSearchCappedMetricName,
			Help: "Total number of candidate route searches that reached the queued path bound",
		},
	)

	SQSQuoteReferenceCheckCounter = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: SQSQuoteReferenceCheckMetricName,
			Help: "Total number of user quotes checked against the reference price, by outcome",
		},
		[]string{"outcome"},
	)

	SQSQuoteReferenceCoingeckoDisagreementCounter = prometheus.NewCounter(
		prometheus.CounterOpts{
			Name: SQSQuoteReferenceCoingeckoDisagreementMetricName,
			Help: "Total number of reference prices where the chain price disagreed with the cached CoinGecko price beyond the margin",
		},
	)
)

func init() {
	prometheus.MustRegister(SQSIngestHandlerProcessBlockHeightGauge)
	prometheus.MustRegister(SQSIngestHandlerProcessBlockDurationGauge)
	prometheus.MustRegister(SQSIngestHandlerProcessBlockErrorCounter)
	prometheus.MustRegister(SQSIngestHandlerCoalescedBlocksCounter)
	prometheus.MustRegister(SQSPricingWorkerCoalescedUpdatesCounter)
	prometheus.MustRegister(SQSPoolLiquidityLastKnownPriceCounter)
	prometheus.MustRegister(SQSIngestHandlerProcessOrderbookPoolErrorCounter)
	prometheus.MustRegister(SQSTransmuterStatusQueryErrorCounter)
	prometheus.MustRegister(SQSIngestUsecaseOrderbooksWithoutTicksGauge)
	prometheus.MustRegister(SQSIngestHandlerPoolParseErrorCounter)
	prometheus.MustRegister(SQSIngestUsecasePanicRecoveredCounter)
	prometheus.MustRegister(SQSPricingWorkerComputeDurationGauge)
	prometheus.MustRegister(SQSPricingWorkerComputeErrorCounter)
	prometheus.MustRegister(SQSPoolLiquidityPricingWorkerComputeDurationGauge)
	prometheus.MustRegister(SQSUpdateAssetsAtHeightIntervalErrorCounter)
	prometheus.MustRegister(SQSPricingErrorCounter)
	prometheus.MustRegister(SQSPricingUnpricedCounter)
	prometheus.MustRegister(SQSPricingFallbackCounter)
	prometheus.MustRegister(SQSPassthroughNumiaAPRsFetchErrorCounter)
	prometheus.MustRegister(SQSPassthroughTimeseriesPoolFeesFetchErrorCounter)
	prometheus.MustRegister(SQSRoutesCacheHitsCounter)
	prometheus.MustRegister(SQSRoutesCacheMissesCounter)
	prometheus.MustRegister(SQSRoutesCacheWritesCounter)
	prometheus.MustRegister(SQSPricingCacheHitsCounter)
	prometheus.MustRegister(SQSPricingCacheMissesCounter)
	prometheus.MustRegister(SQSPricingTruncationCounter)
	prometheus.MustRegister(SQSPricingSpotPriceError)
	prometheus.MustRegister(SQSPricingCoingeckoCacheHitsCounter)
	prometheus.MustRegister(SQSPricingCoingeckoCacheMissesCounter)
	prometheus.MustRegister(SQSPricingCoingeckoRequestsCounter)
	prometheus.MustRegister(SQSPricingCoingeckoRequestedIdsCounter)
	prometheus.MustRegister(SQSPricingCoingeckoOldestAnswerGauge)
	prometheus.MustRegister(SQSPricingCoingeckoIdleGauge)
	prometheus.MustRegister(SQSCandidateRoutesComputeDurationGauge)
	prometheus.MustRegister(SQSCandidateRouteSearchCappedCounter)
	prometheus.MustRegister(SQSQuoteReferenceCheckCounter)
	prometheus.MustRegister(SQSQuoteReferenceCoingeckoDisagreementCounter)
}
