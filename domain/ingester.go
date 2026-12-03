package domain

import "context"

type GRPCIngesterConfig struct {
	// Flag to enable the GRPC ingester server
	Enabled bool `mapstructure:"enabled"`

	// The maximum number of bytes to receive in a single GRPC message
	MaxReceiveMsgSizeBytes int `mapstructure:"max-receive-msg-size-bytes"`

	// The address of the GRPC ingester server
	ServerAddress string `mapstructure:"server-address"`

	// The number of seconds to wait for a connection to the server.
	ServerConnectionTimeoutSeconds int `mapstructure:"server-connection-timeout-seconds"`

	// Plugins encapsulates the plugins config.
	Plugins []Plugin `mapstructure:"plugins"`
}

// BlockPoolMetadata contains the metadata about unique pools
// and denoms modified in a block.
type BlockPoolMetadata struct {
	// DenomPoolLiquidityMap is a map of denoms to their liquidities across pools.
	// These contain all denoms and their liquidity data across all pools.
	DenomPoolLiquidityMap DenomPoolLiquidityMap
	// UpdatedDenoms are the denoms updated within a block.
	UpdatedDenoms map[string]struct{}
	// PoolIDs are the IDs of all pools updated within a block.
	PoolIDs map[uint64]struct{}
	// IsFirstBlock is true if this is the first block being processed after the ingester starts.
	IsFirstBlock bool
	// PricedBelowFloor is true if the prices given to the pricing update listeners with this
	// metadata were computed with a lower min pool liquidity cap than the pricing worker's floor,
	// as in the first block's synchronous run. The pricing worker sets it for every run.
	PricedBelowFloor bool
}

// EndBlockProcessPlugin is a plugin that is called at the end of the block.
type EndBlockProcessPlugin interface {
	// ProcessEndBlock is called at the end of the block.
	ProcessEndBlock(ctx context.Context, blockHeight uint64, metadata BlockPoolMetadata) error
}
