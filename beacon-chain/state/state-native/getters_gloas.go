package state_native

import (
	"bytes"
	"fmt"

	"github.com/OffchainLabs/prysm/v7/beacon-chain/state"
	fieldparams "github.com/OffchainLabs/prysm/v7/config/fieldparams"
	"github.com/OffchainLabs/prysm/v7/config/params"
	"github.com/OffchainLabs/prysm/v7/consensus-types/primitives"
	enginev1 "github.com/OffchainLabs/prysm/v7/proto/engine/v1"
	ethpb "github.com/OffchainLabs/prysm/v7/proto/prysm/v1alpha1"
	"github.com/OffchainLabs/prysm/v7/runtime/version"
	"github.com/OffchainLabs/prysm/v7/time/slots"
)

// LatestBlockHash returns the hash of the latest execution block.
func (b *BeaconState) LatestBlockHash() ([32]byte, error) {
	if b.version < version.Gloas {
		return [32]byte{}, errNotSupported("LatestBlockHash", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	if b.latestBlockHash == nil {
		return [32]byte{}, nil
	}

	return [32]byte(b.latestBlockHash), nil
}

// BuilderPubkey returns the builder pubkey at the provided index.
func (b *BeaconState) BuilderPubkey(builderIndex primitives.BuilderIndex) ([fieldparams.BLSPubkeyLength]byte, error) {
	if b.version < version.Gloas {
		return [fieldparams.BLSPubkeyLength]byte{}, errNotSupported("BuilderPubkey", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	builder, err := b.builderAtIndex(builderIndex)
	if err != nil {
		return [fieldparams.BLSPubkeyLength]byte{}, err
	}

	var pk [fieldparams.BLSPubkeyLength]byte
	copy(pk[:], builder.Pubkey)
	return pk, nil
}

// IsActiveBuilder returns true if the builder placement is finalized and it has not initiated exit.
// Spec v1.7.0-alpha.0 (pseudocode):
// def is_active_builder(state: BeaconState, builder_index: BuilderIndex) -> bool:
//
//	builder = state.builders[builder_index]
//	return (
//	    builder.deposit_epoch < state.finalized_checkpoint.epoch
//	    and builder.withdrawable_epoch == FAR_FUTURE_EPOCH
//	)
func (b *BeaconState) IsActiveBuilder(builderIndex primitives.BuilderIndex) (bool, error) {
	if b.version < version.Gloas {
		return false, errNotSupported("IsActiveBuilder", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	builder, err := b.builderAtIndex(builderIndex)
	if err != nil {
		return false, err
	}

	finalizedEpoch := b.finalizedCheckpoint.Epoch
	return builder.DepositEpoch < finalizedEpoch && builder.WithdrawableEpoch == params.BeaconConfig().FarFutureEpoch, nil
}

// CanBuilderCoverBid returns true if the builder has enough balance to cover the given bid amount.
// Spec v1.7.0-alpha.0 (pseudocode):
// def can_builder_cover_bid(state: BeaconState, builder_index: BuilderIndex, bid_amount: Gwei) -> bool:
//
//	builder_balance = state.builders[builder_index].balance
//	pending_withdrawals_amount = get_pending_balance_to_withdraw_for_builder(state, builder_index)
//	min_balance = MIN_DEPOSIT_AMOUNT + pending_withdrawals_amount
//	if builder_balance < min_balance:
//	    return False
//	return builder_balance - min_balance >= bid_amount
func (b *BeaconState) CanBuilderCoverBid(builderIndex primitives.BuilderIndex, bidAmount primitives.Gwei) (bool, error) {
	if b.version < version.Gloas {
		return false, errNotSupported("CanBuilderCoverBid", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	builder, err := b.builderAtIndex(builderIndex)
	if err != nil {
		return false, err
	}

	pendingBalanceToWithdraw := b.builderPendingBalanceToWithdraw(builderIndex)
	minBalance := params.BeaconConfig().MinDepositAmount + pendingBalanceToWithdraw

	balance := uint64(builder.Balance)
	if balance < minBalance {
		return false, nil
	}

	return balance-minBalance >= uint64(bidAmount), nil
}

// builderAtIndex intentionally returns the underlying pointer without copying.
func (b *BeaconState) builderAtIndex(builderIndex primitives.BuilderIndex) (*ethpb.Builder, error) {
	idx := uint64(builderIndex)
	if idx >= uint64(len(b.builders)) {
		return nil, fmt.Errorf("builder index %d out of range (len=%d)", builderIndex, len(b.builders))
	}

	builder := b.builders[idx]
	if builder == nil {
		return nil, fmt.Errorf("builder at index %d is nil", builderIndex)
	}
	return builder, nil
}

// builderPendingBalanceToWithdraw mirrors get_pending_balance_to_withdraw_for_builder in the spec,
// summing both pending withdrawals and pending payments for a builder.
func (b *BeaconState) builderPendingBalanceToWithdraw(builderIndex primitives.BuilderIndex) uint64 {
	var total uint64
	for _, withdrawal := range b.builderPendingWithdrawals {
		if withdrawal.BuilderIndex == builderIndex {
			total += uint64(withdrawal.Amount)
		}
	}
	for _, payment := range b.builderPendingPayments {
		if payment.Withdrawal.BuilderIndex == builderIndex {
			total += uint64(payment.Withdrawal.Amount)
		}
	}
	return total
}

// BuilderPendingPayments returns a copy of the builder pending payments.
func (b *BeaconState) BuilderPendingPayments() ([]*ethpb.BuilderPendingPayment, error) {
	if b.version < version.Gloas {
		return nil, errNotSupported("BuilderPendingPayments", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	return b.builderPendingPaymentsVal(), nil
}

// IsParentBlockFull returns true if the last committed payload bid was fulfilled with a payload,
// which can only happen when both beacon block and payload were present.
// This function must be called on a beacon state before processing the execution payload bid in the block.
// Spec v1.7.0-alpha.2 (pseudocode):
// def is_parent_block_full(state: BeaconState) -> bool:
//
//	return state.latest_execution_payload_bid.block_hash == state.latest_block_hash
func (b *BeaconState) IsParentBlockFull() (bool, error) {
	if b.version < version.Gloas {
		return false, errNotSupported("IsParentBlockFull", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	if b.latestExecutionPayloadBid == nil {
		return false, nil
	}

	return bytes.Equal(b.latestExecutionPayloadBid.BlockHash, b.latestBlockHash), nil
}

// ExpectedWithdrawalsGloas returns the withdrawals that a proposer will need to pack in the next block
// applied to the current state. It is also used by validators to check that the execution payload carried
// the right number of withdrawals.
//
// Spec v1.7.0-alpha.1:
//
//	def get_expected_withdrawals(state: BeaconState) -> ExpectedWithdrawals:
//	    withdrawal_index = state.next_withdrawal_index
//	    withdrawals: List[Withdrawal] = []
//
//	    # [New in Gloas:EIP7732]
//	    # Get builder withdrawals
//	    builder_withdrawals, withdrawal_index, processed_builder_withdrawals_count = (
//	        get_builder_withdrawals(state, withdrawal_index, withdrawals)
//	    )
//	    withdrawals.extend(builder_withdrawals)
//
//	    # Get partial withdrawals
//	    partial_withdrawals, withdrawal_index, processed_partial_withdrawals_count = (
//	        get_pending_partial_withdrawals(state, withdrawal_index, withdrawals)
//	    )
//	    withdrawals.extend(partial_withdrawals)
//
//	    # [New in Gloas:EIP7732]
//	    # Get builders sweep withdrawals
//	    builders_sweep_withdrawals, withdrawal_index, processed_builders_sweep_count = (
//	        get_builders_sweep_withdrawals(state, withdrawal_index, withdrawals)
//	    )
//	    withdrawals.extend(builders_sweep_withdrawals)
//
//	    # Get validators sweep withdrawals
//	    validators_sweep_withdrawals, withdrawal_index, processed_validators_sweep_count = (
//	        get_validators_sweep_withdrawals(state, withdrawal_index, withdrawals)
//	    )
//	    withdrawals.extend(validators_sweep_withdrawals)
//
//	    return ExpectedWithdrawals(
//	        withdrawals,
//	        # [New in Gloas:EIP7732]
//	        processed_builder_withdrawals_count,
//	        processed_partial_withdrawals_count,
//	        # [New in Gloas:EIP7732]
//	        processed_builders_sweep_count,
//	        processed_validators_sweep_count,
//	    )
func (b *BeaconState) ExpectedWithdrawalsGloas() (state.ExpectedWithdrawalsGloasResult, error) {
	if b.version < version.Gloas {
		return state.ExpectedWithdrawalsGloasResult{}, errNotSupported("ExpectedWithdrawalsGloas", b.version)
	}

	b.lock.RLock()
	defer b.lock.RUnlock()

	cfg := params.BeaconConfig()
	withdrawals := make([]*enginev1.Withdrawal, 0, cfg.MaxWithdrawalsPerPayload)
	withdrawalIndex := b.nextWithdrawalIndex

	withdrawalIndex, processedBuilderWithdrawalsCount, err := b.appendBuilderWithdrawals(withdrawalIndex, &withdrawals)
	if err != nil {
		return state.ExpectedWithdrawalsGloasResult{}, err
	}

	withdrawalIndex, processedPartialWithdrawalsCount, err := b.appendPendingPartialWithdrawals(withdrawalIndex, &withdrawals)
	if err != nil {
		return state.ExpectedWithdrawalsGloasResult{}, err
	}

	withdrawalIndex, nextBuilderIndex, err := b.appendBuildersSweepWithdrawals(withdrawalIndex, &withdrawals)
	if err != nil {
		return state.ExpectedWithdrawalsGloasResult{}, err
	}

	err = b.appendValidatorsSweepWithdrawals(withdrawalIndex, &withdrawals)
	if err != nil {
		return state.ExpectedWithdrawalsGloasResult{}, err
	}

	return state.ExpectedWithdrawalsGloasResult{
		Withdrawals:                      withdrawals,
		ProcessedBuilderWithdrawalsCount: processedBuilderWithdrawalsCount,
		ProcessedPartialWithdrawalsCount: processedPartialWithdrawalsCount,
		NextWithdrawalBuilderIndex:       nextBuilderIndex,
	}, nil
}

// appendBuilderWithdrawals returns builder pending withdrawals, the updated withdrawal index,
// and the processed count, following spec v1.7.0-alpha.2:
//
//	def get_builder_withdrawals(state, withdrawal_index, prior_withdrawals):
//	    withdrawals_limit = MAX_WITHDRAWALS_PER_PAYLOAD - 1
//	    assert len(prior_withdrawals) <= withdrawals_limit
//	    processed_count = 0
//	    withdrawals = []
//	    for withdrawal in state.builder_pending_withdrawals:
//	        if len(prior_withdrawals + withdrawals) >= withdrawals_limit:
//	            break
//	        withdrawals.append(Withdrawal(
//	            index=withdrawal_index,
//	            validator_index=convert_builder_index_to_validator_index(withdrawal.builder_index),
//	            address=withdrawal.fee_recipient,
//	            amount=withdrawal.amount,
//	        ))
//	        withdrawal_index += 1
//	        processed_count += 1
//	    return withdrawals, withdrawal_index, processed_count
func (b *BeaconState) appendBuilderWithdrawals(withdrawalIndex uint64, withdrawals *[]*enginev1.Withdrawal) (uint64, uint64, error) {
	cfg := params.BeaconConfig()
	withdrawalsLimit := int(cfg.MaxWithdrawalsPerPayload - 1)
	ws := *withdrawals
	if len(ws) > withdrawalsLimit {
		return withdrawalIndex, 0, fmt.Errorf("prior withdrawals length %d exceeds limit %d", len(ws), withdrawalsLimit)
	}

	var processedCount uint64
	for _, w := range b.builderPendingWithdrawals {
		if len(ws) >= withdrawalsLimit {
			break
		}

		ws = append(ws, &enginev1.Withdrawal{
			Index:          withdrawalIndex,
			ValidatorIndex: w.BuilderIndex.ToValidatorIndex(),
			Address:        w.FeeRecipient,
			Amount:         uint64(w.Amount),
		})
		withdrawalIndex++
		processedCount++
	}

	*withdrawals = ws
	return withdrawalIndex, processedCount, nil
}

// appendBuildersSweepWithdrawals returns builder sweep withdrawals, the updated withdrawal index,
// and the processed count, following spec v1.7.0-alpha.2:
//
//	def get_builders_sweep_withdrawals(state, withdrawal_index, prior_withdrawals):
//	    epoch = get_current_epoch(state)
//	    builders_limit = min(len(state.builders), MAX_BUILDERS_PER_WITHDRAWALS_SWEEP)
//	    withdrawals_limit = MAX_WITHDRAWALS_PER_PAYLOAD - 1
//	    assert len(prior_withdrawals) <= withdrawals_limit
//	    processed_count = 0
//	    withdrawals = []
//	    builder_index = state.next_withdrawal_builder_index
//	    for _ in range(builders_limit):
//	        if len(prior_withdrawals + withdrawals) >= withdrawals_limit:
//	            break
//	        builder = state.builders[builder_index]
//	        if builder.withdrawable_epoch <= epoch and builder.balance > 0:
//	            withdrawals.append(Withdrawal(
//	                index=withdrawal_index,
//	                validator_index=convert_builder_index_to_validator_index(builder_index),
//	                address=builder.execution_address,
//	                amount=builder.balance,
//	            ))
//	            withdrawal_index += 1
//	        builder_index = BuilderIndex((builder_index + 1) % len(state.builders))
//	        processed_count += 1
//	    return withdrawals, withdrawal_index, processed_count
func (b *BeaconState) appendBuildersSweepWithdrawals(withdrawalIndex uint64, withdrawals *[]*enginev1.Withdrawal) (uint64, primitives.BuilderIndex, error) {
	cfg := params.BeaconConfig()
	withdrawalsLimit := int(cfg.MaxWithdrawalsPerPayload - 1)
	if len(*withdrawals) > withdrawalsLimit {
		return withdrawalIndex, 0, fmt.Errorf("prior withdrawals length %d exceeds limit %d", len(*withdrawals), withdrawalsLimit)
	}

	ws := *withdrawals

	buildersLimit := len(b.builders)
	if maxBuilders := int(cfg.MaxBuildersPerWithdrawalsSweep); buildersLimit > maxBuilders {
		buildersLimit = maxBuilders
	}

	builderIndex := b.nextWithdrawalBuilderIndex
	epoch := slots.ToEpoch(b.slot)
	for i := 0; i < buildersLimit; i++ {
		if len(ws) >= withdrawalsLimit {
			break
		}

		builder := b.builders[builderIndex]
		if builder != nil && builder.WithdrawableEpoch <= epoch && builder.Balance > 0 {
			ws = append(ws, &enginev1.Withdrawal{
				Index:          withdrawalIndex,
				ValidatorIndex: builderIndex.ToValidatorIndex(),
				Address:        builder.ExecutionAddress,
				Amount:         uint64(builder.Balance),
			})
			withdrawalIndex++
		}

		builderIndex = primitives.BuilderIndex((uint64(builderIndex) + 1) % uint64(len(b.builders)))
	}

	*withdrawals = ws
	return withdrawalIndex, builderIndex, nil
}
