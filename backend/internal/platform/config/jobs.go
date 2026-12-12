package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	jobMaxAttemptsVariable          = "JOB_MAX_ATTEMPTS"
	jobLeaseDurationVariable        = "JOB_LEASE_DURATION"
	jobLeaseRenewalIntervalVariable = "JOB_LEASE_RENEWAL_INTERVAL"
	jobFirstRetryDelayVariable      = "JOB_FIRST_RETRY_DELAY"
	jobSecondRetryDelayVariable     = "JOB_SECOND_RETRY_DELAY"
	jobRecoveryIntervalVariable     = "JOB_RECOVERY_INTERVAL"
	jobRecoveryBatchSizeVariable    = "JOB_RECOVERY_BATCH_SIZE"

	defaultJobMaxAttempts          = 3
	defaultJobLeaseDuration        = 2 * time.Minute
	defaultJobLeaseRenewalInterval = 30 * time.Second
	defaultJobFirstRetryDelay      = 30 * time.Second
	defaultJobSecondRetryDelay     = 2 * time.Minute
	defaultJobRecoveryInterval     = 30 * time.Second
	defaultJobRecoveryBatchSize    = 50
)

// JobsConfig holds the processing job timings both processes need: the API writes the configured attempt bound onto every job it enqueues, and the worker claims, leases and requeues jobs by the rest.
type JobsConfig struct {
	MaxAttempts          int
	LeaseDuration        time.Duration
	LeaseRenewalInterval time.Duration
	FirstRetryDelay      time.Duration
	SecondRetryDelay     time.Duration
	RecoveryInterval     time.Duration
	RecoveryBatchSize    int
}

// loadJobsConfig loads the processing job configuration, which both the API and the worker process validate at startup.
func loadJobsConfig() (JobsConfig, error) {
	maxAttempts := defaultJobMaxAttempts
	if value, ok := os.LookupEnv(jobMaxAttemptsVariable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return JobsConfig{}, fmt.Errorf("%s must be an integer greater than zero", jobMaxAttemptsVariable)
		}
		maxAttempts = parsed
	}

	leaseDuration, err := loadJobDuration(jobLeaseDurationVariable, defaultJobLeaseDuration)
	if err != nil {
		return JobsConfig{}, err
	}

	leaseRenewalInterval, err := loadJobDuration(jobLeaseRenewalIntervalVariable, defaultJobLeaseRenewalInterval)
	if err != nil {
		return JobsConfig{}, err
	}

	firstRetryDelay, err := loadJobDuration(jobFirstRetryDelayVariable, defaultJobFirstRetryDelay)
	if err != nil {
		return JobsConfig{}, err
	}

	secondRetryDelay, err := loadJobDuration(jobSecondRetryDelayVariable, defaultJobSecondRetryDelay)
	if err != nil {
		return JobsConfig{}, err
	}

	recoveryInterval, err := loadJobDuration(jobRecoveryIntervalVariable, defaultJobRecoveryInterval)
	if err != nil {
		return JobsConfig{}, err
	}

	recoveryBatchSize := defaultJobRecoveryBatchSize
	if value, ok := os.LookupEnv(jobRecoveryBatchSizeVariable); ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || parsed < 1 {
			return JobsConfig{}, fmt.Errorf("%s must be an integer greater than zero", jobRecoveryBatchSizeVariable)
		}
		recoveryBatchSize = parsed
	}

	return JobsConfig{
		MaxAttempts:          maxAttempts,
		LeaseDuration:        leaseDuration,
		LeaseRenewalInterval: leaseRenewalInterval,
		FirstRetryDelay:      firstRetryDelay,
		SecondRetryDelay:     secondRetryDelay,
		RecoveryInterval:     recoveryInterval,
		RecoveryBatchSize:    recoveryBatchSize,
	}, nil
}

// loadJobDuration reads one job duration, falling back to the default when the variable is absent.
func loadJobDuration(variable string, fallback time.Duration) (time.Duration, error) {
	if value, ok := os.LookupEnv(variable); ok {
		parsed, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("%s must be a positive duration", variable)
		}

		return parsed, nil
	}

	return fallback, nil
}
