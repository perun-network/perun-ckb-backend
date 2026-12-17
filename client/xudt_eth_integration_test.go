//go:build xudt_integration && xudt_eth_integration

package client_test

import (
	"context"
	"crypto/rand"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi/bind"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/nervosnetwork/ckb-sdk-go/v2/types"
	"github.com/perun-network/perun-eth-backend/bindings/assetholdereth"
	ethchannel "github.com/perun-network/perun-eth-backend/channel"
	ethwallet "github.com/perun-network/perun-eth-backend/wallet"
	"github.com/perun-network/perun-eth-backend/wallet/simple"
	"github.com/stretchr/testify/require"
	"perun.network/go-perun/channel"
	gpwallet "perun.network/go-perun/wallet"
	ckbchannel "perun.network/perun-ckb-backend/channel"
	"perun.network/perun-ckb-backend/channel/asset"
	ckbclient "perun.network/perun-ckb-backend/client"
	ckbaddress "perun.network/perun-ckb-backend/wallet/address"
	"perun.network/perun-ckb-backend/xudt"
)

func TestXUDTEthLifecycle(t *testing.T) {
	const (
		ethBackend  = ethwallet.BackendID
		ckbBackend  = ckbchannel.CKBBackendID
		ethGasLimit = 2_000_000
	)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	eth, err := ethclient.DialContext(ctx, "ws://127.0.0.1:8545")
	require.NoError(t, err)
	defer eth.Close()
	chainID, err := eth.ChainID(ctx)
	require.NoError(t, err)
	require.Equal(t, int64(1337), chainID.Int64())
	fixture, ckbRPC := newXUDTFixture(t)
	ckbAccounts, ckbSigners := fixture.wallets(t, true)

	var ethAccounts [2]gpwallet.Account
	var parts [2]map[gpwallet.BackendID]gpwallet.Address
	var cb ethchannel.ContractBackend
	var payer accounts.Account
	for i, fixtureKey := range fixture.Keys {
		key, err := crypto.ToECDSA(fixtureKey.Serialize())
		require.NoError(t, err)
		wallet := simple.NewWallet(key)
		ethAddress := crypto.PubkeyToAddress(key.PublicKey)
		ethAccount, err := wallet.Unlock(ethwallet.AsWalletAddr(ethAddress))
		require.NoError(t, err)
		ethAccounts[i] = ethAccount
		parts[i] = map[gpwallet.BackendID]gpwallet.Address{ethBackend: ethAccount.Address(), ckbBackend: ckbAccounts[i].Address()}
		if i == 0 {
			payer = accounts.Account{Address: ethAddress}
			var result any
			require.NoError(t, eth.Client().CallContext(ctx, &result, "hardhat_setBalance", ethAddress, "0x3635c9adc5dea00000"))
			cb = ethchannel.NewContractBackend(eth, ethchannel.MakeChainID(chainID), simple.NewTransactor(wallet, ethtypes.NewLondonSigner(chainID)), 1)
		}
	}
	ethAdjudicator, err := ethchannel.DeployAdjudicator(ctx, cb, payer)
	require.NoError(t, err)
	holderAddress, err := ethchannel.DeployETHAssetholder(ctx, cb, ethAdjudicator, payer)
	require.NoError(t, err)
	holder, err := assetholdereth.NewAssetholdereth(holderAddress, eth)
	require.NoError(t, err)

	token := fixture.Tokens[2]
	deployment := fixture.Deployment
	deployment.FeeShannon = 50_000
	deployment.XUDTs = map[types.Hash]xudt.Config{token.Script.Hash(): token}
	var ckb [2]*ckbclient.Client
	for i := range ckb {
		ckb[i], err = ckbclient.NewClient(ckbRPC, ckbSigners[i], deployment)
		require.NoError(t, err)
	}
	tokenAsset, err := asset.NewXUDTAsset(token.Script, 400*100_000_000)
	require.NoError(t, err)
	xudtAsset := asset.NewNervosAsset(*tokenAsset, asset.MakeCCID(asset.MakeContractID("03")))
	ethAsset := ethchannel.NewAsset(chainID, holderAddress)
	tokenFunding := new(big.Int).Lsh(big.NewInt(1), 80)
	tokenPayment := new(big.Int).Lsh(big.NewInt(1), 70)
	ethFunding := big.NewInt(1_000_000_000_000_000_000)
	ethPayment := big.NewInt(500_000_000_000_000_000)

	for i, action := range []string{"close", "abort", "dispute"} {
		t.Run(action, func(t *testing.T) {
			var nonce [32]byte
			_, err := rand.Read(nonce[:])
			require.NoError(t, err)
			params, err := channel.NewParams(3, parts[:], channel.NoApp(), channel.NonceFromBytes(nonce[:]), true, false, channel.Aux{})
			require.NoError(t, err)
			ethID, err := ethchannel.CalcID(params)
			require.NoError(t, err)
			ckbID, err := ckbchannel.Backend.CalcID(params)
			require.NoError(t, err)
			require.Equal(t, ethID, ckbID, "the same participants must identify one channel on both chains")
			state := &channel.State{
				ID: params.ID(), App: channel.NoApp(), Data: channel.NoData(),
				Allocation: *channel.NewAllocation(2, []gpwallet.BackendID{ethBackend, ckbBackend}, ethAsset, &xudtAsset),
			}
			state.Allocation.SetAssetBalances(ethAsset, []channel.Bal{new(big.Int).Set(ethFunding), new(big.Int)})
			state.Allocation.SetAssetBalances(&xudtAsset, []channel.Bal{new(big.Int).Set(tokenFunding), new(big.Int).Set(tokenFunding)})
			var ckbBalances [2]*big.Int
			for j := range ckbBalances {
				ckbBalances[j] = xudtBalance(t, ctx, ckbRPC, ckbAccounts[j].Address().(*ckbaddress.Participant).PaymentScript, &token.Script)
			}
			// Each party holds the signed initial state before either ledger is funded.
			signState := func() []gpwallet.Sig {
				signatures := make([]gpwallet.Sig, len(parts))
				for j := range parts {
					sig, err := ckbchannel.Backend.Sign(ckbAccounts[j], state)
					require.NoError(t, err)
					valid, err := ethchannel.Verify(parts[j][ethBackend], state, sig)
					require.NoError(t, err)
					require.True(t, valid, "the same signature must verify against the Ethereum encoding")
					signatures[j] = sig
				}
				return signatures
			}
			signatures := signState()
			waitForIndexer := func() {
				// CKB submission waits for commitment. The next transaction or
				// balance check needs the committed outputs to be indexed as well.
				tip, err := ckbRPC.GetTipHeader(ctx)
				require.NoError(t, err)
				require.Eventually(t, func() bool {
					indexed, err := ckbRPC.GetIndexerTip(ctx)
					return err == nil && indexed != nil && indexed.BlockNumber >= tip.Number
				}, 20*time.Second, 200*time.Millisecond)
			}

			pcts, err := ckb[0].Start(ctx, params, state)
			require.NoError(t, err, "CKB initial funding")
			waitForIndexer()
			depositOpts, err := cb.NewTransactor(ctx, ethGasLimit, payer)
			require.NoError(t, err)
			depositOpts.Value = ethFunding
			fundingID := ethchannel.FundingID(params.ID(), parts[0][ethBackend])
			deposit, err := holder.Deposit(depositOpts, fundingID, ethFunding)
			require.NoError(t, err, "ETH initial funding")
			_, err = cb.ConfirmTransaction(ctx, deposit, payer)
			require.NoError(t, err)
			deposited, err := holder.Holdings(&bind.CallOpts{Context: ctx}, fundingID)
			require.NoError(t, err)
			require.Zero(t, ethFunding.Cmp(deposited))

			if action == "abort" {
				require.NoError(t, ckb[0].Abort(ctx, pcts, params, state))
			} else {
				require.NoError(t, ckb[1].Fund(ctx, pcts, state, params), "CKB counterparty funding")
				waitForIndexer()
				state.Version++
				state.Allocation.TransferBalance(0, 1, ethAsset, ethPayment)
				state.Allocation.TransferBalance(1, 0, &xudtAsset, tokenPayment)
				state.IsFinal = action == "close"
				ckbBalances[0].Add(ckbBalances[0], tokenPayment)
				ckbBalances[1].Sub(ckbBalances[1], tokenPayment)
				signatures = signState()
			}

			receivers := [2]common.Address{{18: byte(i + 1), 19: 1}, {18: byte(i + 1), 19: 2}}
			var ethAdjudicators [2]*ethchannel.Adjudicator
			var requests [2]channel.AdjudicatorReq
			for j := range parts {
				ethAdjudicators[j] = ethchannel.NewAdjudicator(cb, ethAdjudicator, receivers[j], payer, ethGasLimit)
				requests[j] = channel.AdjudicatorReq{
					Params: params, Idx: channel.Index(j),
					Acc: map[gpwallet.BackendID]gpwallet.Account{ethBackend: ethAccounts[j], ckbBackend: ckbAccounts[j]},
					Tx:  channel.Transaction{State: state, Sigs: signatures},
				}
			}
			if action == "close" {
				require.NoError(t, ckb[0].Close(ctx, state.ID, state, signatures, params))
			} else {
				if action == "dispute" {
					require.NoError(t, ckb[0].Dispute(ctx, state.ID, state, signatures, params))
					waitForIndexer()
				}
				require.NoError(t, ethAdjudicators[0].Register(ctx, requests[0], nil))
				var result any
				require.NoError(t, eth.Client().CallContext(ctx, &result, "evm_increaseTime", 6))
				require.NoError(t, eth.Client().CallContext(ctx, &result, "evm_mine"))
				if action == "dispute" {
					tip, err := ckbRPC.GetTipHeader(ctx)
					require.NoError(t, err)
					require.Eventually(t, func() bool {
						next, err := ckbRPC.GetTipHeader(ctx)
						return err == nil && next.Timestamp > tip.Timestamp+3000
					}, 20*time.Second, 200*time.Millisecond)
					require.NoError(t, ckb[0].ForceClose(ctx, state.ID, state, params))
				}
			}
			waitForIndexer()
			for j := range parts {
				before, err := eth.BalanceAt(ctx, receivers[j], nil)
				require.NoError(t, err)
				require.NoError(t, ethAdjudicators[j].Withdraw(ctx, requests[j], nil))
				want := state.Balances[0][j]
				got, err := eth.BalanceAt(ctx, receivers[j], nil)
				require.NoError(t, err)
				got.Sub(got, before)
				require.Zero(t, want.Cmp(got), "ETH receiver %d wants %s, got %s", j, want, got)
				got = xudtBalance(t, ctx, ckbRPC, ckbAccounts[j].Address().(*ckbaddress.Participant).PaymentScript, &token.Script)
				require.Zero(t, ckbBalances[j].Cmp(got), "xUDT receiver %d wants %s, got %s", j, ckbBalances[j], got)
			}
			_, _, _, _, err = ckb[0].GetChannelWithID(ctx, state.ID)
			require.ErrorIs(t, err, ckbclient.ErrNoChannelLiveCell)
		})
	}
}
