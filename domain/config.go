package domain

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/mitchellh/mapstructure"
	orderbookplugindomain "github.com/osmosis-labs/sqs/domain/orderbook/plugin"
	passthroughdomain "github.com/osmosis-labs/sqs/domain/passthrough"
	"github.com/spf13/viper"
)

// Plugin defines the interface for the plugins.
type Plugin interface {
	IsEnabled() bool
	GetName() string
}

// Config defines the config for the sidecar query server.
type Config struct {
	// Defines the web server configuration.
	ServerAddress string `mapstructure:"server-address"`

	// Defines whether the server should run from state files or not.
	ServeFromState bool `mapstructure:"serve-from-state"`

	// PprofEnabled registers the /debug/pprof profiling endpoints and starts the localhost:6062
	// profiling server. Off by default: they expose
	// process internals and on-demand CPU profiling, so enable them only where they cannot be
	// reached publicly.
	PprofEnabled bool `mapstructure:"pprof-enabled"`

	// DebugEndpointsEnabled registers the state dump endpoints (POST /router/store-state,
	// /ingest/store-state and /tokens/store-state, and GET /router/state). Off by default:
	// they are unauthenticated and expensive.
	DebugEndpointsEnabled bool `mapstructure:"debug-endpoints-enabled"`

	// Defines the logger configuration.
	LoggerFilename     string `mapstructure:"logger-filename"`
	LoggerIsProduction bool   `mapstructure:"logger-is-production"`
	LoggerLevel        string `mapstructure:"logger-level"`

	ChainTendermintRPCEndpoint        string `mapstructure:"grpc-tendermint-rpc-endpoint"`
	ChainTendermintRPCEndpointTimeout uint   `mapstructure:"grpc-tendermint-rpc-endpoint-timeout"` // Timeout in seconds
	ChainGRPCGatewayEndpoint          string `mapstructure:"grpc-gateway-endpoint"`
	ChainID                           string `mapstructure:"chain-id"`
	SkipChainAvailabilityCheck        bool   `mapstructure:"skip-chain-availability-check"`

	// Chain registry assets URL.
	ChainRegistryAssetsFileURL string `mapstructure:"chain-registry-assets-url"`

	// Chain registry token fees URL.
	ChainRegistryTokenFeesFileURL string `mapstructure:"chain-registry-token-fees-url"`

	// Defines the block interval at which the assets are updated.
	UpdateAssetsHeightInterval int `mapstructure:"update-assets-height-interval"`

	FlightRecord *FlightRecordConfig `mapstructure:"flight-record"`

	// Router encapsulates the router config.
	Router *RouterConfig `mapstructure:"router"`

	// Pools encapsulates the pools config.
	Pools *PoolsConfig `mapstructure:"pools"`

	Pricing *PricingConfig `mapstructure:"pricing"`

	// Passthrough encapsulates the passthrough module config.
	Passthrough *passthroughdomain.PassthroughConfig `mapstructure:"passthrough"`

	// GRPC ingester server configuration.
	GRPCIngester *GRPCIngesterConfig `mapstructure:"grpc-ingester"`

	// Trades encapsulates the trade ingestion config.
	Trades *TradesConfig `mapstructure:"trades"`

	// OpenTelemetry configuration.
	OTEL *OTELConfig `mapstructure:"otel"`

	// SideCarQueryServer CORS configuration.
	CORS *CORSConfig `mapstructure:"cors"`
}

const envPrefix = "SQS"

var DefaultConfig = Config{
	ServerAddress:                     ":9092",
	LoggerFilename:                    "sqs.log",
	LoggerIsProduction:                false,
	LoggerLevel:                       "info",
	ChainTendermintRPCEndpoint:        "http://localhost:26657",
	ChainTendermintRPCEndpointTimeout: 5,
	ChainGRPCGatewayEndpoint:          "localhost:9090",
	ChainID:                           "osmosis-1",
	SkipChainAvailabilityCheck:        false,
	ChainRegistryAssetsFileURL:        "https://raw.githubusercontent.com/osmosis-labs/assetlists/main/osmosis-1/generated/frontend/assetlist.json",
	ChainRegistryTokenFeesFileURL:     "https://raw.githubusercontent.com/cosmos/chain-registry/master/osmosis/chain.json",
	UpdateAssetsHeightInterval:        200,
	FlightRecord: &FlightRecordConfig{
		Enabled:          true,
		TraceThresholdMS: 1000,
		TraceFileName:    "/tmp/sqs-flight-record.trace",
	},
	Pools: &PoolsConfig{
		TransmuterCodeIDs: []uint64{
			148,
			254,
		},
		AlloyedTransmuterCodeIDs: []uint64{
			814,
			867,
			996,
		},
		OrderbookCodeIDs: []uint64{
			885,
		},
		GeneralCosmWasmCodeIDs: []uint64{
			503,
			572,
			773,
			641,
			842,
		},
	},
	Router: &RouterConfig{
		PreferredPoolIDs:                 []uint64{},
		ExcludedPoolIDs:                  []uint64{},
		MaxPoolsPerRoute:                 4,
		MaxRoutes:                        20,
		MaxSplitRoutes:                   3,
		MinPoolLiquidityCap:              0,
		RouteCacheEnabled:                false,
		CandidateRouteCacheExpirySeconds: 1200,
		RankedRouteCacheExpirySeconds:    45,
		DynamicMinLiquidityCapFiltersDesc: []DynamicMinLiquidityCapFilterEntry{
			{
				MinTokensCap: 1000000,
				FilterValue:  40000,
			},
			{
				MinTokensCap: 250000,
				FilterValue:  15000,
			},
			{
				MinTokensCap: 10000,
				FilterValue:  1000,
			},
			{
				MinTokensCap: 1000,
				FilterValue:  10,
			},
			{
				MinTokensCap: 1,
				FilterValue:  1,
			},
		},
		QuoteReferenceCheck: QuoteReferenceCheckConfig{
			Enabled:          false,
			WarnDeviation:    0.2,
			RefuseDustQuotes: true,
			DustThreshold:    0.99,
			CoingeckoMargin:  0.1,
		},
		ExcludedOutDenoms: []string{
			// Native WBTC, retired on osmosis-1 at the v33 upgrade: it can't be sent over IBC and is
			// only redeemed through WBTC merchants, so it must not be taken back out of allBTC.
			"factory/osmo1z0qrq605sjgcqpylfl4aa6s90x738j7m58wyatt0tdzflg2ha26q67k743/wbtc",
		},
	},
	Pricing: &PricingConfig{
		CacheExpiryMs:              2000,
		DefaultSource:              0,
		DefaultQuoteHumanDenom:     "usdc",
		MaxPoolsPerRoute:           4,
		MaxRoutes:                  20,
		MinPoolLiquidityCap:        1000,
		CoingeckoUrl:               "https://api.coingecko.com/api/v3/simple/price",
		CoingeckoQuoteCurrency:     "usd",
		CoingeckoRefreshIntervalMs: 5 * 60 * 1000,
		WorkerMinPoolLiquidityCap:  1000,
		QuoteUSDPeg: QuoteUSDPegConfig{
			Enabled:         false,
			WarnDeviation:   0.01,
			SevereDeviation: 0.05,
		},
	},
	Passthrough: &passthroughdomain.PassthroughConfig{
		NumiaURL:                     "https://data.app.osmosis.zone",
		TimeseriesURL:                "https://data.stage.osmosis.zone",
		APRFetchIntervalMinutes:      5,
		PoolFeesFetchIntervalMinutes: 5,
	},
	GRPCIngester: &GRPCIngesterConfig{
		Enabled:                        true,
		MaxReceiveMsgSizeBytes:         20971520, // 20 MB
		ServerAddress:                  ":50051",
		ServerConnectionTimeoutSeconds: 10,
		Plugins: []Plugin{
			&OrderBookPluginConfig{
				Enabled: true,
				Name:    orderbookplugindomain.OrderbookOrdersCachePlugin,
			},
			&OrderBookPluginConfig{
				Enabled: false,
				Name:    orderbookplugindomain.OrderbookFillbotPlugin,
			},
			&OrderBookPluginConfig{
				Enabled: false,
				Name:    orderbookplugindomain.OrderbookClaimbotPlugin,
			},
		},
	},
	Trades: &TradesConfig{
		Enabled:          false,
		RetentionHours:   8 * 24,
		MaxCatchUpBlocks: 100,
		QuoteDenoms: []string{
			"factory/osmo147h5x9pcj7lm0cttlaefx6sqq5vdfnmwfcqxkmjd7exqm9gc7grqhr75m0/alloyed/allUSDC",
			"ibc/498A0751C798A0D9A389AA3691123DADA57DAA4FE165D5C75894505B876BA6E4", // USDC.noble
			"factory/osmo1em6xs47hd82806f5cxgyufguxrrc7l0aqx7nzzptjuqgswczk8csavdxek/alloyed/allUSDT",
			"uosmo",
		},
	},
	OTEL: &OTELConfig{
		Enabled:     true,
		Environment: "sqs-dev",
	},
	CORS: &CORSConfig{
		AllowedHeaders: "Origin, Accept, Content-Type, X-Requested-With, X-Server-Time, Accept-Encoding, sentry-trace, baggage",
		AllowedMethods: "HEAD, GET, POST, DELETE, OPTIONS, PATCH, PUT",
		AllowedOrigin:  "*",
	},
}

// UnmarshalConfig handles the custom unmarshaling for the Config struct.
// Additionally, it sets up environment variable mappings using reflection.
// It also handles the Plugins field by decoding it using a custom decode hook.
// It uses Viper to handle environment variables and reflection to automatically generate environment variable mappings.
// CONTRACT: viper.ReadInConfig() is called before this function.
func UnmarshalConfig() (*Config, error) {
	config := DefaultConfig

	viper.SetEnvPrefix(envPrefix)
	viper.AutomaticEnv()
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))

	// Set up environment variable mappings using reflection
	bindEnvRecursive(reflect.ValueOf(&config), "")

	// Use Viper's Unmarshal method to decode the configuration, except for the Plugins field
	if err := viper.Unmarshal(&config, viper.DecodeHook(
		mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToSliceHookFunc(","),
			viperDecodeHookFunc(),
		)),
	); err != nil {
		return nil, err
	}

	return &config, nil
}

// viperDecodeHookFunc creates a custom decode hook to handle the Plugins field.
func viperDecodeHookFunc() mapstructure.DecodeHookFunc {
	return func(f reflect.Type, t reflect.Type, data any) (any, error) {
		// Default handling for non-Plugin fields
		if t != reflect.TypeFor[[]Plugin]() {
			return data, nil
		}

		// Cast the plugins data to a slice of interfaces
		pluginsDataSlice, ok := data.([]any)
		if !ok {
			return nil, errors.New("invalid plugins field")
		}

		plugins := make([]Plugin, 0)

		// Iterate over the plugins data and decode each plugin
		for _, pluginData := range pluginsDataSlice {
			// Cast the plugins map to a map[string]interface{}
			pluginsMap, ok := pluginData.(map[string]any)
			if !ok {
				return nil, errors.New("invalid plugins field")
			}

			name, ok := pluginsMap["name"].(string)
			if !ok {
				return nil, fmt.Errorf("plugin name missing or not a string")
			}

			plugin := PluginFactory(name)
			if plugin == nil {
				return nil, fmt.Errorf("unsupported plugin type: %s", name)
			}

			if err := mapstructure.Decode(pluginsMap, plugin); err != nil {
				return nil, err
			}

			plugins = append(plugins, plugin)
		}

		return plugins, nil
	}
}

// Automatically generate environment variable mappings for all fields,
// including nested structs, without having to manually specify each binding.
// For example, if a mapstructure tag is "foo", the environment variable will be "SQS_FOO".
// If nested structs are present such as "foo.bar", the environment variable will be "SQS_FOO_BAR".
func bindEnvRecursive(v reflect.Value, prefix string) {
	t := v.Type()

	// Assume pointer to struct
	if t.Kind() == reflect.Pointer {
		v = v.Elem()
		t = v.Type()
	}

	// If not a struct after dereferencing, return
	if t.Kind() != reflect.Struct {
		return
	}

	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		value := v.Field(i)

		// Get the mapstructure tag, if any
		tag := field.Tag.Get("mapstructure")
		if tag == "" {
			tag = strings.ToLower(field.Name)
		}

		envName := prefix + tag

		// For nested structs, recurse
		if value.Kind() == reflect.Struct || (value.Kind() == reflect.Pointer && value.Elem().Kind() == reflect.Struct) {
			bindEnvRecursive(value, envName+".")
		} else {
			// Bind the environment variable
			if err := viper.BindEnv(envName); err != nil {
				panic(err)
			}
		}
	}
}

// OrderBookPluginConfig encapsulates the order book plugin configuration.
type OrderBookPluginConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Name    string `mapstructure:"name"`
}

// GetName implements Plugin.
func (o *OrderBookPluginConfig) GetName() string {
	return o.Name
}

// IsEnabled implements Plugins.
func (o *OrderBookPluginConfig) IsEnabled() bool {
	return o.Enabled
}

var _ Plugin = &OrderBookPluginConfig{}

// OTELConfig represents OpenTelemetry configuration.
type OTELConfig struct {
	Enabled     bool   `mapstructure:"enabled"`
	Environment string `mapstructure:"environment"`
}

// CORSConfig represents HTTP CORS headers configuration.
type CORSConfig struct {
	// Specifies Access-Control-Allow-Headers header value.
	AllowedHeaders string `mapstructure:"allowed-headers"`
	// Specifies Access-Control-Allow-Methods header value.
	AllowedMethods string `mapstructure:"allowed-methods"`
	// Specifies Access-Control-Allow-Origin header value.
	AllowedOrigin string `mapstructure:"allowed-origin"`
}

// FlightRecordConfig encapsulates the flight recording configuration.
type FlightRecordConfig struct {
	// Enabled defines if the flight recording is enabled.
	Enabled bool `mapstructure:"enabled"`
	// TraceThresholdMS defines the trace threshold in milliseconds.
	TraceThresholdMS int `mapstructure:"trace-threshold-ms"`
	// TraceFileName defines the trace file name to output to.
	TraceFileName string `mapstructure:"trace-file-name"`
}

// Validate validates the config. Returns an error if the config is invalid.
// Nil is returned if the config is valid.
func (c Config) Validate() error {
	// Validate the dynamic min liquidity cap filters.
	if err := validateDynamicMinLiquidityCapDesc(c.Router.DynamicMinLiquidityCapFiltersDesc); err != nil {
		return err
	}

	// Validate the quote reference check thresholds.
	if _, err := c.Router.QuoteReferenceCheck.Thresholds(); err != nil {
		return err
	}

	if c.Pricing != nil {
		if err := c.Pricing.QuoteUSDPeg.Validate(); err != nil {
			return err
		}
		// The peg check reads CoinGecko prices as US dollars, so another quote currency would report false depegs.
		if c.Pricing.QuoteUSDPeg.Enabled && !strings.EqualFold(strings.TrimSpace(c.Pricing.CoingeckoQuoteCurrency), "usd") {
			return fmt.Errorf("quote USD peg check needs coingecko-quote-currency usd, got %q", c.Pricing.CoingeckoQuoteCurrency)
		}
	}

	if c.Trades != nil {
		if err := c.Trades.Validate(); err != nil {
			return err
		}
		if c.Trades.Enabled && (c.GRPCIngester == nil || !c.GRPCIngester.Enabled) {
			return errors.New("trades ingestion requires the grpc ingester to be enabled")
		}
	}

	return nil
}

// validateDynamicMinLiquidityCapFiltersDesc validates the dynamic min liquidity cap filters.
// Returns an error if the filters are invalid. Nil is returned if the filters are valid.
// The filters must be in descending order both by min tokens capitalization and filter value.
func validateDynamicMinLiquidityCapDesc(values []DynamicMinLiquidityCapFilterEntry) error {
	if len(values) == 0 {
		return nil
	}

	previousMinTokensCap := values[0].MinTokensCap
	previousFilterValue := values[0].FilterValue
	for i := range values {
		if values[i].MinTokensCap > previousMinTokensCap {
			return fmt.Errorf("min_tokens_cap must be in descending order")
		}

		if values[i].FilterValue > previousFilterValue {
			return fmt.Errorf("filter_value must be in descending order")
		}

		previousMinTokensCap = values[i].MinTokensCap
		previousFilterValue = values[i].FilterValue
	}

	return nil
}

// PluginFactory creates a Plugin instance based on the provided name.
func PluginFactory(name string) Plugin {
	switch name {
	case orderbookplugindomain.OrderbookOrdersCachePlugin:
		return &OrderBookPluginConfig{}
	case orderbookplugindomain.OrderbookFillbotPlugin:
		return &OrderBookPluginConfig{}
	case orderbookplugindomain.OrderbookClaimbotPlugin:
		return &OrderBookPluginConfig{}
	case orderbookplugindomain.CustomSubmodulePlugin:
		return &OrderBookPluginConfig{}
	// Add cases for other plugins as needed
	default:
		return nil
	}
}
