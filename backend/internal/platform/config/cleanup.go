package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	cleanupConcurrencyVariable          = "CLEANUP_CONCURRENCY"
	cleanupLeaseDurationVariable        = "CLEANUP_LEASE_DURATION"
	cleanupLeaseRenewalIntervalVariable = "CLEANUP_LEASE_RENEWAL_INTERVAL"
	cleanupBackoffBaseVariable          = "CLEANUP_BACKOFF_BASE"
	cleanupBackoffMaxVariable           = "CLEANUP_BACKOFF_MAX"
	cleanupRecoveryIntervalVariable     = "CLEANUP_RECOVERY_INTERVAL"
	cleanupRecoveryBatchSizeVariable    = "CLEANUP_RECOVERY_BATCH_SIZE"

	defaultCleanupConcurrency          = 1
	defaultCleanupLeaseDuration        = 2 * time.Minute
	defaultCleanupLeaseRenewalInterval = 30 * time.Second
	defaultCleanupBackoffBase          = 30 * time.Second
	defaultCleanupBackoffMax           = time.Hour
	defaultCleanupRecoveryInterval     = 30 * time.Second
	defaultCleanupRecoveryBatchSize    = 50
)

type CleanupConfig struct {
	Concurrency          int
	LeaseDuration        time.Duration
	LeaseRenewalInterval time.Duration
	BackoffBase          time.Duration
	BackoffMax           time.Duration
	RecoveryInterval     time.Duration
	RecoveryBatchSize    int
}

func loadCleanupConfig() (CleanupConfig, error) {
	concurrency := defaultCleanupConcurrency
	if value, ok := os.LookupEnv(cleanupConcurrencyVariable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return CleanupConfig{}, fmt.Errorf("%s must be an integer greater than zero", cleanupConcurrencyVariable)
		}
		concurrency = parsed
	}

	leaseDuration, err := loadJobDuration(cleanupLeaseDurationVariable, defaultCleanupLeaseDuration)
	if err != nil {
		return CleanupConfig{}, err
	}

	leaseRenewalInterval, err := loadJobDuration(cleanupLeaseRenewalIntervalVariable, defaultCleanupLeaseRenewalInterval)
	if err != nil {
		return CleanupConfig{}, err
	}
	if leaseRenewalInterval >= leaseDuration {
		return CleanupConfig{}, fmt.Errorf("%s must be shorter than %s", cleanupLeaseRenewalIntervalVariable, cleanupLeaseDurationVariable)
	}

	backoffBase, err := loadJobDuration(cleanupBackoffBaseVariable, defaultCleanupBackoffBase)
	if err != nil {
		return CleanupConfig{}, err
	}

	backoffMax, err := loadJobDuration(cleanupBackoffMaxVariable, defaultCleanupBackoffMax)
	if err != nil {
		return CleanupConfig{}, err
	}
	if backoffMax < backoffBase {
		return CleanupConfig{}, fmt.Errorf("%s must not be shorter than %s", cleanupBackoffMaxVariable, cleanupBackoffBaseVariable)
	}

	recoveryInterval, err := loadJobDuration(cleanupRecoveryIntervalVariable, defaultCleanupRecoveryInterval)
	if err != nil {
		return CleanupConfig{}, err
	}

	recoveryBatchSize := defaultCleanupRecoveryBatchSize
	if value, ok := os.LookupEnv(cleanupRecoveryBatchSizeVariable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return CleanupConfig{}, fmt.Errorf("%s must be an integer greater than zero", cleanupRecoveryBatchSizeVariable)
		}
		recoveryBatchSize = parsed
	}

	return CleanupConfig{
		Concurrency:          concurrency,
		LeaseDuration:        leaseDuration,
		LeaseRenewalInterval: leaseRenewalInterval,
		BackoffBase:          backoffBase,
		BackoffMax:           backoffMax,
		RecoveryInterval:     recoveryInterval,
		RecoveryBatchSize:    recoveryBatchSize,
	}, nil
}
