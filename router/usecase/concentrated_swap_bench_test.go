package usecase_test

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/osmosis-labs/osmosis/osmomath"
	cosmwasm "github.com/osmosis-labs/sqs/domain/cosmwasm"
	"github.com/osmosis-labs/sqs/router/usecase/pools"
)

func BenchmarkConcentratedSwapMainnet(b *testing.B) {
	s := RouterTestSuite{}
	s.SetT(&testing.T{})
	for _, p := range s.SetupMainnetState().Pools {
		if p.GetId() != 1436 {
			continue
		}
		pool, err := pools.NewRoutablePool(p, NATIVE_WBTC, USDC, osmomath.ZeroDec(), cosmwasm.CosmWasmPoolsParams{})
		if err != nil {
			b.Fatal(err)
		}
		for _, tc := range []struct {
			name   string
			amount int64
		}{
			{"single", 100_000},
			{"multi", 100_000_000},
			{"10WBTC", 1_000_000_000},
		} {
			b.Run(tc.name, func(b *testing.B) {
				in := sdk.NewInt64Coin(NATIVE_WBTC, tc.amount)
				for b.Loop() {
					if _, err := pool.CalculateTokenOutByTokenIn(b.Context(), in); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
		return
	}
	b.Fatal("missing WBTC/USDC pool 1436")
}
