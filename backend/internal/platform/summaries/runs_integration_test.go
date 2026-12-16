package summaries

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// concurrentRunCreators is how many first creates race for one processing job.
const concurrentRunCreators = 4

func TestCreateOrLoadCreatesOneRunPerJobAndLoadsItAgain(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "run-create@example.com")
	documentID := seedDocument(t, pool, userID, "run-create.pdf")
	jobID := seedProcessingJob(t, pool, documentID)

	params := CreateRunParams{
		DocumentID:         documentID,
		ProcessingJobID:    jobID,
		Attempt:            1,
		ContentFingerprint: fingerprintHex("first"),
	}
	created, err := repository.CreateOrLoad(ctx, params)
	if err != nil {
		t.Fatalf("CreateOrLoad() error = %v", err)
	}
	if created.ID == uuid.Nil {
		t.Error("CreateOrLoad() id = nil, want a generated run id")
	}
	if created.DocumentID != documentID || created.ProcessingJobID != jobID {
		t.Errorf("CreateOrLoad() references = (%s, %s), want (%s, %s)",
			created.DocumentID, created.ProcessingJobID, documentID, jobID)
	}
	if created.Attempt != 1 || created.Status != statusRunning {
		t.Errorf("CreateOrLoad() attempt and status = (%d, %q), want (1, running)", created.Attempt, created.Status)
	}
	if created.ContentFingerprint != params.ContentFingerprint {
		t.Errorf("CreateOrLoad() fingerprint = %q, want %q", created.ContentFingerprint, params.ContentFingerprint)
	}
	if created.CompletedAt != nil || created.ErrorMessage != nil {
		t.Errorf("CreateOrLoad() completion = (%v, %v), want both NULL for a fresh run", created.CompletedAt, created.ErrorMessage)
	}
	if created.StartedAt.IsZero() || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Errorf("CreateOrLoad() timestamps = (%v, %v, %v), want all set",
			created.StartedAt, created.CreatedAt, created.UpdatedAt)
	}

	// The stored run wins over the parameters a retry would record, so a job never gains a second run.
	reloadParams := params
	reloadParams.Attempt = 3
	reloadParams.ContentFingerprint = fingerprintHex("changed")
	loaded, err := repository.CreateOrLoad(ctx, reloadParams)
	if err != nil {
		t.Fatalf("CreateOrLoad() the second time error = %v", err)
	}
	if loaded.ID != created.ID {
		t.Errorf("CreateOrLoad() the second time id = %s, want the stored run %s", loaded.ID, created.ID)
	}
	if loaded.Attempt != created.Attempt || loaded.ContentFingerprint != created.ContentFingerprint {
		t.Errorf("CreateOrLoad() the second time = (attempt %d, fingerprint %q), want the stored run (attempt %d, fingerprint %q)",
			loaded.Attempt, loaded.ContentFingerprint, created.Attempt, created.ContentFingerprint)
	}
	if rows := countRunRows(t, pool, jobID); rows != 1 {
		t.Errorf("stored run rows = %d, want 1", rows)
	}

	byJob, err := repository.LoadByJob(ctx, jobID)
	if err != nil {
		t.Fatalf("LoadByJob() error = %v", err)
	}
	if byJob.ID != created.ID || byJob.Status != statusRunning {
		t.Errorf("LoadByJob() = (id %s, status %q), want (id %s, running)", byJob.ID, byJob.Status, created.ID)
	}
}

func TestCreateOrLoadLoadsTheRunOfAnotherJobSeparately(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "run-two-jobs@example.com")
	firstJob := seedProcessingJob(t, pool, seedDocument(t, pool, userID, "first-job.pdf"))
	secondJob := seedProcessingJob(t, pool, seedDocument(t, pool, userID, "second-job.pdf"))

	first, err := repository.CreateOrLoad(ctx, CreateRunParams{
		DocumentID:         documentOfJob(t, pool, firstJob),
		ProcessingJobID:    firstJob,
		Attempt:            1,
		ContentFingerprint: fingerprintHex("first"),
	})
	if err != nil {
		t.Fatalf("CreateOrLoad() for the first job error = %v", err)
	}
	second, err := repository.CreateOrLoad(ctx, CreateRunParams{
		DocumentID:         documentOfJob(t, pool, secondJob),
		ProcessingJobID:    secondJob,
		Attempt:            1,
		ContentFingerprint: fingerprintHex("second"),
	})
	if err != nil {
		t.Fatalf("CreateOrLoad() for the second job error = %v", err)
	}

	if first.ID == second.ID {
		t.Errorf("CreateOrLoad() run ids = (%s, %s), want one run per job", first.ID, second.ID)
	}
	loaded, err := repository.LoadByJob(ctx, secondJob)
	if err != nil {
		t.Fatalf("LoadByJob() for the second job error = %v", err)
	}
	if loaded.ID != second.ID || loaded.ContentFingerprint != second.ContentFingerprint {
		t.Errorf("LoadByJob() for the second job = (id %s, fingerprint %q), want the run of that job (id %s, fingerprint %q)",
			loaded.ID, loaded.ContentFingerprint, second.ID, second.ContentFingerprint)
	}
}

func TestCreateOrLoadReturnsOneRunWhenCreatesRace(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "run-race@example.com")
	documentID := seedDocument(t, pool, userID, "run-race.pdf")
	jobID := seedProcessingJob(t, pool, documentID)

	runs := make([]uuid.UUID, concurrentRunCreators)
	errs := make([]error, concurrentRunCreators)
	var waiting sync.WaitGroup
	for creator := 0; creator < concurrentRunCreators; creator++ {
		waiting.Add(1)
		go func(creator int) {
			defer waiting.Done()
			run, err := repository.CreateOrLoad(ctx, CreateRunParams{
				DocumentID:         documentID,
				ProcessingJobID:    jobID,
				Attempt:            creator + 1,
				ContentFingerprint: fingerprintHex(uuid.NewString()),
			})
			if err == nil {
				runs[creator] = run.ID
			}
			errs[creator] = err
		}(creator)
	}
	waiting.Wait()

	for creator, err := range errs {
		if err != nil {
			t.Fatalf("CreateOrLoad() of creator %d error = %v", creator, err)
		}
	}
	for creator, id := range runs {
		if id != runs[0] {
			t.Errorf("CreateOrLoad() of creator %d returned run %s, want the one run %s every creator shares", creator, id, runs[0])
		}
	}
	if rows := countRunRows(t, pool, jobID); rows != 1 {
		t.Errorf("stored run rows = %d, want 1", rows)
	}
}

func TestCreateOrLoadRejectsUnknownReferences(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()

	if _, err := repository.CreateOrLoad(ctx, CreateRunParams{
		DocumentID:         uuid.New(),
		ProcessingJobID:    uuid.New(),
		Attempt:            1,
		ContentFingerprint: fingerprintHex("unknown"),
	}); err == nil {
		t.Error("CreateOrLoad() for unknown references error = nil, want a rejection")
	}

	userID := seedUser(t, pool, "run-unknown-job@example.com")
	documentID := seedDocument(t, pool, userID, "run-unknown-job.pdf")
	if _, err := repository.CreateOrLoad(ctx, CreateRunParams{
		DocumentID:         documentID,
		ProcessingJobID:    uuid.New(),
		Attempt:            1,
		ContentFingerprint: fingerprintHex("unknown"),
	}); err == nil {
		t.Error("CreateOrLoad() for an unknown processing job error = nil, want a rejection")
	}
	if rows := countRunRows(t, pool, uuid.New()); rows != 0 {
		t.Errorf("stored run rows = %d, want 0 after the rejections", rows)
	}
}

func TestLoadByJobReportsErrRunNotFound(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()

	run, err := repository.LoadByJob(ctx, uuid.New())
	if !errors.Is(err, ErrRunNotFound) {
		t.Errorf("LoadByJob() for an unknown job error = %v, want summaries.ErrRunNotFound", err)
	}
	if run != nil {
		t.Errorf("LoadByJob() for an unknown job = %+v, want no run", run)
	}
}

func TestAppendSectionAppendsTheNextContiguousSection(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	first, err := repository.AppendSection(ctx, AppendSectionParams{
		RunID:              runID,
		SectionIndex:       1,
		SourceChunkIndices: []int32{1, 2},
		SummaryText:        "first section",
	})
	if err != nil {
		t.Fatalf("AppendSection() the first section error = %v", err)
	}
	if first.SectionIndex != 1 || first.RunID != runID || first.ID == uuid.Nil {
		t.Errorf("AppendSection() the first section = (index %d, run %s, id %s), want (1, %s, a generated id)",
			first.SectionIndex, first.RunID, first.ID, runID)
	}
	if first.CreatedAt.IsZero() {
		t.Error("AppendSection() created at = zero, want the stored timestamp")
	}

	second, err := repository.AppendSection(ctx, AppendSectionParams{
		RunID:              runID,
		SectionIndex:       2,
		SourceChunkIndices: []int32{3},
		SummaryText:        "second section",
		InputTokens:        int32Pointer(40),
		OutputTokens:       int32Pointer(12),
	})
	if err != nil {
		t.Fatalf("AppendSection() the second section error = %v", err)
	}
	if second.SectionIndex != 2 || !reflect.DeepEqual(second.SourceChunkIndices, []int32{3}) {
		t.Errorf("AppendSection() the second section = (index %d, chunks %v), want (2, [3])",
			second.SectionIndex, second.SourceChunkIndices)
	}
	if second.InputTokens == nil || *second.InputTokens != 40 || second.OutputTokens == nil || *second.OutputTokens != 12 {
		t.Errorf("AppendSection() the second section tokens = (%v, %v), want (40, 12)", second.InputTokens, second.OutputTokens)
	}

	// The rows are rewritten in reverse physical order, so a read that dropped ORDER BY would return the second section first.
	want := []SectionSummary{
		{SectionIndex: 1, SummaryText: "first section", SourceChunkIndices: []int32{1, 2}},
		{
			SectionIndex: 2, SummaryText: "second section", SourceChunkIndices: []int32{3},
			InputTokens: int32Pointer(40), OutputTokens: int32Pointer(12),
		},
	}
	if _, err := pool.Exec(ctx, "DELETE FROM section_summaries WHERE summarization_run_id = $1", runID); err != nil {
		t.Fatalf("delete the appended sections error = %v", err)
	}
	for _, section := range []SectionSummary{want[1], want[0]} {
		if _, err := pool.Exec(ctx, `INSERT INTO section_summaries
			(summarization_run_id, section_index, source_chunk_indices, summary_text, input_tokens, output_tokens)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			runID, section.SectionIndex, section.SourceChunkIndices, section.SummaryText,
			section.InputTokens, section.OutputTokens); err != nil {
			t.Fatalf("rewrite stored section %d error = %v", section.SectionIndex, err)
		}
	}

	sections, err := repository.Sections(ctx, runID)
	if err != nil {
		t.Fatalf("Sections() error = %v", err)
	}
	if len(sections) != len(want) {
		t.Fatalf("Sections() count = %d, want %d", len(sections), len(want))
	}
	for position, section := range sections {
		expected := want[position]
		if section.RunID != runID || section.ID == uuid.Nil || section.CreatedAt.IsZero() ||
			section.SectionIndex != expected.SectionIndex || section.SummaryText != expected.SummaryText ||
			!reflect.DeepEqual(section.SourceChunkIndices, expected.SourceChunkIndices) ||
			!reflect.DeepEqual(section.InputTokens, expected.InputTokens) ||
			!reflect.DeepEqual(section.OutputTokens, expected.OutputTokens) {
			t.Errorf("Sections() section %d = (index %d, run %s, text %q, chunks %v, tokens (%v, %v)), want (index %d, run %s, text %q, chunks %v, tokens (%v, %v))",
				position, section.SectionIndex, section.RunID, section.SummaryText, section.SourceChunkIndices,
				section.InputTokens, section.OutputTokens,
				expected.SectionIndex, runID, expected.SummaryText, expected.SourceChunkIndices,
				expected.InputTokens, expected.OutputTokens)
		}
	}
	if rows := countSectionRows(t, pool, runID); rows != 2 {
		t.Errorf("stored section rows = %d, want 2", rows)
	}
}

func TestAppendSectionRejectsOutOfOrderAndDuplicateAppends(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	// The first section of a run is index one, so anything before it is out of order.
	if _, err := repository.AppendSection(ctx, sectionParams(runID, 2)); !errors.Is(err, ErrSectionOutOfOrder) {
		t.Errorf("AppendSection() before any section error = %v, want summaries.ErrSectionOutOfOrder", err)
	}
	if _, err := repository.AppendSection(ctx, sectionParams(runID, 1)); err != nil {
		t.Fatalf("AppendSection() the first section error = %v", err)
	}
	if _, err := repository.AppendSection(ctx, sectionParams(runID, 1)); !errors.Is(err, ErrSectionOutOfOrder) {
		t.Errorf("AppendSection() the same index again error = %v, want summaries.ErrSectionOutOfOrder", err)
	}
	if _, err := repository.AppendSection(ctx, sectionParams(runID, 3)); !errors.Is(err, ErrSectionOutOfOrder) {
		t.Errorf("AppendSection() past a gap error = %v, want summaries.ErrSectionOutOfOrder", err)
	}
	if _, err := repository.AppendSection(ctx, sectionParams(runID, 0)); err == nil {
		t.Error("AppendSection() with index zero error = nil, want a rejection")
	}

	sections, err := repository.Sections(ctx, runID)
	if err != nil {
		t.Fatalf("Sections() error = %v", err)
	}
	if len(sections) != 1 || sections[0].SectionIndex != 1 {
		t.Errorf("Sections() after the rejections = %+v, want the single first section", sections)
	}
}

func TestAppendSectionKeepsOneRowWhenAppendsRace(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	errs := make([]error, 2)
	var waiting sync.WaitGroup
	for appendix := 0; appendix < len(errs); appendix++ {
		waiting.Add(1)
		go func(appendix int) {
			defer waiting.Done()
			_, errs[appendix] = repository.AppendSection(ctx, sectionParams(runID, 1))
		}(appendix)
	}
	waiting.Wait()

	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrSectionOutOfOrder):
		default:
			t.Fatalf("AppendSection() of a racy first section error = %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("racy first sections that succeeded = %d, want 1", succeeded)
	}
	if rows := countSectionRows(t, pool, runID); rows != 1 {
		t.Errorf("stored section rows = %d, want 1", rows)
	}
}

func TestAppendSectionRejectsASettledRun(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	completedRun := seedRun(t, pool, repository)
	failedRun := seedRun(t, pool, repository)

	if err := repository.Complete(ctx, completedRun); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if err := repository.Fail(ctx, failedRun, errors.New("provider unavailable")); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}

	if _, err := repository.AppendSection(ctx, sectionParams(completedRun, 1)); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("AppendSection() to a completed run error = %v, want summaries.ErrRunNotRunning", err)
	}
	if _, err := repository.AppendSection(ctx, sectionParams(failedRun, 1)); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("AppendSection() to a failed run error = %v, want summaries.ErrRunNotRunning", err)
	}
}

func TestAppendSectionReportsErrRunNotFound(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()

	if _, err := repository.AppendSection(ctx, sectionParams(uuid.New(), 1)); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("AppendSection() to an unknown run error = %v, want summaries.ErrRunNotFound", err)
	}
}

func TestSectionsReturnsAnEmptyRunAndReportsErrRunNotFound(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	sections, err := repository.Sections(ctx, runID)
	if err != nil {
		t.Fatalf("Sections() of a run without sections error = %v", err)
	}
	if sections == nil {
		t.Error("Sections() of a run without sections = nil, want an empty slice")
	}
	if len(sections) != 0 {
		t.Errorf("Sections() of a run without sections = %+v, want none", sections)
	}

	loaded, err := repository.Sections(ctx, uuid.New())
	if !errors.Is(err, ErrRunNotFound) {
		t.Errorf("Sections() for an unknown run error = %v, want summaries.ErrRunNotFound", err)
	}
	if loaded != nil {
		t.Errorf("Sections() for an unknown run = %+v, want no sections", loaded)
	}
}

func TestCompleteMarksTheRunCompletedAndRejectsRepeatSettling(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	if err := repository.Complete(ctx, runID); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}

	run, err := repository.LoadByJob(ctx, jobOfRun(t, pool, runID))
	if err != nil {
		t.Fatalf("LoadByJob() after the completion error = %v", err)
	}
	if run.Status != StatusCompleted {
		t.Errorf("LoadByJob() status = %q, want completed", run.Status)
	}
	if run.CompletedAt == nil {
		t.Error("LoadByJob() completed at = nil, want the completion timestamp")
	} else if run.CompletedAt.Before(run.StartedAt) {
		t.Errorf("LoadByJob() completed at = %v, want it no earlier than the start %v", run.CompletedAt, run.StartedAt)
	}
	if run.ErrorMessage != nil {
		t.Errorf("LoadByJob() error message = %q, want NULL for a completed run", *run.ErrorMessage)
	}
	if run.UpdatedAt.Before(run.StartedAt) {
		t.Errorf("LoadByJob() updated at = %v, want it no earlier than the start %v", run.UpdatedAt, run.StartedAt)
	}

	if err := repository.Complete(ctx, runID); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Complete() again error = %v, want summaries.ErrRunNotRunning", err)
	}
	if err := repository.Fail(ctx, runID, errors.New("too late")); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Fail() of a completed run error = %v, want summaries.ErrRunNotRunning", err)
	}
}

func TestFailRecordsTheCauseAndRejectsRepeatSettling(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	if err := repository.Fail(ctx, runID, errors.New("  provider timeout  ")); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}

	run, err := repository.LoadByJob(ctx, jobOfRun(t, pool, runID))
	if err != nil {
		t.Fatalf("LoadByJob() after the failure error = %v", err)
	}
	if run.Status != statusFailed {
		t.Errorf("LoadByJob() status = %q, want failed", run.Status)
	}
	if run.ErrorMessage == nil || *run.ErrorMessage != "provider timeout" {
		t.Errorf("LoadByJob() error message = %v, want the trimmed cause", run.ErrorMessage)
	}
	// Spec 4.8 reserves completed_at for a successful completion, so a failed run keeps the column NULL.
	if run.CompletedAt != nil {
		t.Errorf("LoadByJob() completed at = %v, want NULL for a failed run", *run.CompletedAt)
	}
	if run.UpdatedAt.Before(run.StartedAt) {
		t.Errorf("LoadByJob() updated at = %v, want it no earlier than the start %v", run.UpdatedAt, run.StartedAt)
	}

	if err := repository.Fail(ctx, runID, errors.New("second failure")); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Fail() again error = %v, want summaries.ErrRunNotRunning", err)
	}
	if err := repository.Complete(ctx, runID); !errors.Is(err, ErrRunNotRunning) {
		t.Errorf("Complete() of a failed run error = %v, want summaries.ErrRunNotRunning", err)
	}
}

func TestFailWithoutACauseLeavesTheErrorMessageNull(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	runID := seedRun(t, pool, repository)

	if err := repository.Fail(ctx, runID, nil); err != nil {
		t.Fatalf("Fail() without a cause error = %v", err)
	}

	run, err := repository.LoadByJob(ctx, jobOfRun(t, pool, runID))
	if err != nil {
		t.Fatalf("LoadByJob() after the failure error = %v", err)
	}
	if run.Status != statusFailed || run.ErrorMessage != nil || run.CompletedAt != nil {
		t.Errorf("LoadByJob() after the failure = (status %q, error message %v, completed at %v), want (failed, NULL, NULL)",
			run.Status, run.ErrorMessage, run.CompletedAt)
	}
}

func TestCompleteAndFailReportErrRunNotFound(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()

	if err := repository.Complete(ctx, uuid.New()); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("Complete() for an unknown run error = %v, want summaries.ErrRunNotFound", err)
	}
	if err := repository.Fail(ctx, uuid.New(), errors.New("cause")); !errors.Is(err, ErrRunNotFound) {
		t.Errorf("Fail() for an unknown run error = %v, want summaries.ErrRunNotFound", err)
	}
}

func TestRestartReplacesTheRunAndDiscardsItsSections(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "run-restart@example.com")
	documentID := seedDocument(t, pool, userID, "run-restart.pdf")
	jobID := seedProcessingJob(t, pool, documentID)

	params := CreateRunParams{
		DocumentID:         documentID,
		ProcessingJobID:    jobID,
		Attempt:            1,
		ContentFingerprint: fingerprintHex("first"),
	}
	discarded, err := repository.CreateOrLoad(ctx, params)
	if err != nil {
		t.Fatalf("CreateOrLoad() error = %v", err)
	}
	for _, index := range []int{1, 2} {
		if _, err := repository.AppendSection(ctx, sectionParams(discarded.ID, index)); err != nil {
			t.Fatalf("AppendSection() section %d error = %v", index, err)
		}
	}
	// The discarded run is failed with its cause first, which is the order the summarization engine restarts in.
	if err := repository.Fail(ctx, discarded.ID, errors.New("extracted content changed since the run was recorded")); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}

	freshParams := params
	freshParams.Attempt = 2
	freshParams.ContentFingerprint = fingerprintHex("second")
	fresh, err := repository.Restart(ctx, freshParams)
	if err != nil {
		t.Fatalf("Restart() error = %v", err)
	}
	if fresh.ID == discarded.ID {
		t.Errorf("Restart() id = %s, want a run that replaces the discarded one", fresh.ID)
	}
	if fresh.Attempt != 2 || fresh.ContentFingerprint != freshParams.ContentFingerprint {
		t.Errorf("Restart() attempt and fingerprint = (%d, %q), want (%d, %q)",
			fresh.Attempt, fresh.ContentFingerprint, freshParams.Attempt, freshParams.ContentFingerprint)
	}
	if fresh.Status != statusRunning {
		t.Errorf("Restart() status = %q, want running", fresh.Status)
	}
	if fresh.CompletedAt != nil || fresh.ErrorMessage != nil {
		t.Errorf("Restart() completion = (%v, %v), want both NULL for a fresh run", fresh.CompletedAt, fresh.ErrorMessage)
	}
	if fresh.StartedAt.Before(discarded.StartedAt) {
		t.Errorf("Restart() started at = %v, want it no earlier than %v", fresh.StartedAt, discarded.StartedAt)
	}
	if rows := countRunRows(t, pool, jobID); rows != 1 {
		t.Errorf("stored run rows = %d, want the one run the job keeps", rows)
	}

	sections, err := repository.Sections(ctx, fresh.ID)
	if err != nil {
		t.Fatalf("Sections() of the fresh run error = %v", err)
	}
	if len(sections) != 0 {
		t.Errorf("Sections() of the fresh run = %+v, want the discarded sections gone", sections)
	}
	if rows := countSectionRows(t, pool, fresh.ID); rows != 0 {
		t.Errorf("stored section rows of the fresh run = %d, want 0", rows)
	}
	// The fresh run accepts appends from one again, which is what makes a restart resumable.
	if _, err := repository.AppendSection(ctx, sectionParams(fresh.ID, 1)); err != nil {
		t.Errorf("AppendSection() to the fresh run error = %v", err)
	}
}

func TestRestartRejectsInvalidAndUnknownReferences(t *testing.T) {
	pool := newSummaryTestPool(t)
	repository := newRunTestRepository(t, pool)
	ctx := context.Background()
	userID := seedUser(t, pool, "run-restart-invalid@example.com")
	documentID := seedDocument(t, pool, userID, "run-restart-invalid.pdf")
	jobID := seedProcessingJob(t, pool, documentID)

	valid := CreateRunParams{
		DocumentID:         documentID,
		ProcessingJobID:    jobID,
		Attempt:            1,
		ContentFingerprint: fingerprintHex("valid"),
	}
	zeroAttempt := valid
	zeroAttempt.Attempt = 0
	blankFingerprint := valid
	blankFingerprint.ContentFingerprint = "   "
	unknownDocument := valid
	unknownDocument.DocumentID = uuid.New()
	unknownJob := valid
	unknownJob.ProcessingJobID = uuid.New()

	for name, params := range map[string]CreateRunParams{
		"a zero attempt":            zeroAttempt,
		"a blank fingerprint":       blankFingerprint,
		"an unknown document":       unknownDocument,
		"an unknown processing job": unknownJob,
	} {
		if _, err := repository.Restart(ctx, params); err == nil {
			t.Errorf("Restart() with %s error = nil, want a rejection", name)
		}
	}
	if rows := countRunRows(t, pool, jobID); rows != 0 {
		t.Errorf("stored run rows = %d, want 0 after the rejections", rows)
	}
}

// newRunTestRepository builds the run repository under test over an established pool.
func newRunTestRepository(t *testing.T, pool *pgxpool.Pool) *RunRepository {
	t.Helper()

	repository, err := NewRunRepository(pool)
	if err != nil {
		t.Fatalf("NewRunRepository() error = %v", err)
	}

	return repository
}

// seedRun seeds a document with its processing job and the running summarization run of that job, returning the run id.
func seedRun(t *testing.T, pool *pgxpool.Pool, repository *RunRepository) uuid.UUID {
	t.Helper()

	ctx := context.Background()
	userID := seedUser(t, pool, "run-seed-"+uuid.NewString()+"@example.com")
	documentID := seedDocument(t, pool, userID, "run-seed-"+uuid.NewString()+".pdf")
	jobID := seedProcessingJob(t, pool, documentID)

	run, err := repository.CreateOrLoad(ctx, CreateRunParams{
		DocumentID:         documentID,
		ProcessingJobID:    jobID,
		Attempt:            1,
		ContentFingerprint: fingerprintHex(jobID.String()),
	})
	if err != nil {
		t.Fatalf("CreateOrLoad() to seed a run error = %v", err)
	}

	return run.ID
}

// sectionParams returns the append parameters of one section index of a run.
func sectionParams(runID uuid.UUID, sectionIndex int) AppendSectionParams {
	return AppendSectionParams{
		RunID:              runID,
		SectionIndex:       sectionIndex,
		SourceChunkIndices: []int32{int32(sectionIndex)},
		SummaryText:        "section summary",
	}
}

// seedProcessingJob inserts the queued processing job of a document, returning its id.
func seedProcessingJob(t *testing.T, pool *pgxpool.Pool, documentID uuid.UUID) uuid.UUID {
	t.Helper()

	id := uuid.New()
	if _, err := pool.Exec(context.Background(), "INSERT INTO processing_jobs (id, document_id) VALUES ($1, $2)", id, documentID); err != nil {
		t.Fatalf("insert processing job error = %v", err)
	}

	return id
}

// documentOfJob reads the document a seeded processing job belongs to.
func documentOfJob(t *testing.T, pool *pgxpool.Pool, jobID uuid.UUID) uuid.UUID {
	t.Helper()

	var documentID uuid.UUID
	if err := pool.QueryRow(context.Background(), "SELECT document_id FROM processing_jobs WHERE id = $1", jobID).Scan(&documentID); err != nil {
		t.Fatalf("read the document of processing job %s error = %v", jobID, err)
	}

	return documentID
}

// jobOfRun reads the processing job a run belongs to.
func jobOfRun(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) uuid.UUID {
	t.Helper()

	var jobID uuid.UUID
	if err := pool.QueryRow(context.Background(), "SELECT processing_job_id FROM summarization_runs WHERE id = $1", runID).Scan(&jobID); err != nil {
		t.Fatalf("read the processing job of run %s error = %v", runID, err)
	}

	return jobID
}

// countRunRows reads the number of stored runs of a processing job, so the assertions do not depend on the repository's own queries.
func countRunRows(t *testing.T, pool *pgxpool.Pool, jobID uuid.UUID) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM summarization_runs WHERE processing_job_id = $1", jobID).Scan(&rows); err != nil {
		t.Fatalf("count run rows error = %v", err)
	}

	return rows
}

// countSectionRows reads the number of stored sections of a run.
func countSectionRows(t *testing.T, pool *pgxpool.Pool, runID uuid.UUID) int {
	t.Helper()

	var rows int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM section_summaries WHERE summarization_run_id = $1", runID).Scan(&rows); err != nil {
		t.Fatalf("count section rows error = %v", err)
	}

	return rows
}

// fingerprintHex returns a stand-in content fingerprint that is distinct per seed.
func fingerprintHex(seed string) string {
	digest := uuid.NewSHA1(uuid.Nil, []byte(seed)).String()
	repeat := 64/len(digest) + 1

	return (digest + strings.Repeat("f", repeat*len(digest)))[:64]
}
