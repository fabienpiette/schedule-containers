package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/fabienpiette/schedule-containers/internal/models"
)

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_version (
			version INTEGER PRIMARY KEY
		);
		CREATE TABLE IF NOT EXISTS schedules (
			id TEXT PRIMARY KEY,
			container_name TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			stack_name TEXT NOT NULL DEFAULT '',
			start_cron TEXT NOT NULL,
			stop_cron TEXT NOT NULL,
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			on_demand_enabled BOOLEAN NOT NULL DEFAULT FALSE,
			on_demand_url TEXT NOT NULL DEFAULT '',
			idle_timeout_sec INTEGER NOT NULL DEFAULT 0,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`)
	if err != nil {
		return err
	}

	var version int
	row := s.db.QueryRow("SELECT MAX(version) FROM schema_version")
	if row.Scan(&version) != nil {
		version = 0
	}
	if version < 1 {
		_, err = s.db.Exec("INSERT OR IGNORE INTO schema_version (version) VALUES (1)")
		if err != nil {
			return err
		}
		version = 1
	}

	if version < 2 {
		_, err = s.db.Exec(`
			CREATE TABLE IF NOT EXISTS tags (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL UNIQUE,
				start_cron TEXT NOT NULL,
				stop_cron TEXT NOT NULL,
				enabled BOOLEAN NOT NULL DEFAULT TRUE,
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			);
			ALTER TABLE schedules ADD COLUMN tag_id TEXT;
			CREATE UNIQUE INDEX IF NOT EXISTS idx_schedules_tag_container ON schedules(tag_id, container_name) WHERE tag_id IS NOT NULL;
			UPDATE schema_version SET version = 2 WHERE version = 1;
			INSERT OR IGNORE INTO schema_version (version) VALUES (2);
		`)
		if err != nil {
			return err
		}
	}

	if version < 3 {
		_, err = s.db.Exec(`
			ALTER TABLE schedules ADD COLUMN startup_delay_sec INTEGER NOT NULL DEFAULT 0;
			UPDATE schema_version SET version = 3;
			INSERT OR IGNORE INTO schema_version (version) VALUES (3);
		`)
		if err != nil {
			return err
		}
	}

	if version < 4 {
		_, err = s.db.Exec(`
			CREATE TABLE IF NOT EXISTS stacks (
				id TEXT PRIMARY KEY,
				name TEXT NOT NULL UNIQUE,
				display_name TEXT NOT NULL DEFAULT '',
				start_cron TEXT NOT NULL DEFAULT '',
				stop_cron TEXT NOT NULL DEFAULT '',
				enabled BOOLEAN NOT NULL DEFAULT TRUE,
				on_demand_enabled BOOLEAN NOT NULL DEFAULT FALSE,
				on_demand_url TEXT NOT NULL DEFAULT '',
				primary_container TEXT NOT NULL DEFAULT '',
				idle_timeout_sec INTEGER NOT NULL DEFAULT 0,
				startup_delay_sec INTEGER NOT NULL DEFAULT 0,
				created_at TIMESTAMP NOT NULL,
				updated_at TIMESTAMP NOT NULL
			);
			UPDATE schema_version SET version = 4;
			INSERT OR IGNORE INTO schema_version (version) VALUES (4);
		`)
		if err != nil {
			return err
		}
	}

	if version < 5 {
		_, err = s.db.Exec(`
			CREATE TABLE IF NOT EXISTS users (
				id            TEXT PRIMARY KEY,
				username      TEXT NOT NULL UNIQUE,
				password_hash TEXT NOT NULL DEFAULT '',
				role          TEXT NOT NULL DEFAULT 'reader',
				oidc_subject  TEXT UNIQUE,
				created_at    TIMESTAMP NOT NULL,
				updated_at    TIMESTAMP NOT NULL
			);
			CREATE TABLE IF NOT EXISTS sessions (
				token      TEXT PRIMARY KEY,
				user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
				expires_at TIMESTAMP NOT NULL,
				created_at TIMESTAMP NOT NULL
			);
			CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
			CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
			UPDATE schema_version SET version = 5;
			INSERT OR IGNORE INTO schema_version (version) VALUES (5);
		`)
		if err != nil {
			return err
		}
	}

	if version < 6 {
		_, err = s.db.Exec(`
			CREATE TABLE IF NOT EXISTS log_rules (
				id              TEXT PRIMARY KEY,
				container_name  TEXT NOT NULL,
				pattern         TEXT NOT NULL,
				match_type      TEXT NOT NULL DEFAULT 'substring',
				enabled         INTEGER NOT NULL DEFAULT 1,
				cooldown_sec    INTEGER NOT NULL DEFAULT 60,
				disabled_reason TEXT,
				last_matched_at TIMESTAMP,
				created_at      TIMESTAMP NOT NULL,
				updated_at      TIMESTAMP NOT NULL
			);
			CREATE INDEX IF NOT EXISTS idx_log_rules_container ON log_rules(container_name);
			UPDATE schema_version SET version = 6;
			INSERT OR IGNORE INTO schema_version (version) VALUES (6);
		`)
		if err != nil {
			return err
		}
	}

	if version < 7 {
		// Schedules created through the REST API before display names were
		// defaulted in the store were saved blank; show their container name.
		// The blank check runs in Go, not SQL: SQLite's TRIM strips only
		// spaces, and the backfill must agree with defaultDisplayName.
		if err := s.backfillBlankDisplayNames(); err != nil {
			return err
		}
		_, err = s.db.Exec(`
			UPDATE schema_version SET version = 7;
			INSERT OR IGNORE INTO schema_version (version) VALUES (7);
		`)
		if err != nil {
			return err
		}
	}

	return nil
}

// --- Schedule CRUD ---

// isBlankDisplayName is the one definition of "no display name", shared by
// the write paths and the v7 backfill.
func isBlankDisplayName(name string) bool {
	return strings.TrimSpace(name) == ""
}

// defaultDisplayName gives a schedule without a display name its container
// name, so every write path (API, form, CLI, import, tags) agrees.
func defaultDisplayName(schedule *models.Schedule) {
	if isBlankDisplayName(schedule.DisplayName) {
		schedule.DisplayName = schedule.ContainerName
	}
}

// backfillBlankDisplayNames sets display_name to container_name on every
// schedule whose display name is blank. It is idempotent, so an interrupted
// migration can simply run it again.
func (s *Store) backfillBlankDisplayNames() error {
	rows, err := s.db.Query(`SELECT id, COALESCE(display_name, '') FROM schedules`)
	if err != nil {
		return fmt.Errorf("backfill display names: %w", err)
	}
	var blank []string
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return fmt.Errorf("backfill display names: %w", err)
		}
		if isBlankDisplayName(name) {
			blank = append(blank, id)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("backfill display names: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("backfill display names: %w", err)
	}
	for _, id := range blank {
		if _, err := s.db.Exec(`UPDATE schedules SET display_name = container_name WHERE id = ?`, id); err != nil {
			return fmt.Errorf("backfill display name %s: %w", id, err)
		}
	}
	if len(blank) > 0 {
		slog.Info("store: backfilled blank schedule display names", "count", len(blank))
	}
	return nil
}

func (s *Store) CreateSchedule(ctx context.Context, schedule *models.Schedule) (*models.Schedule, error) {
	now := time.Now().UTC()
	schedule.ID = uuid.New().String()
	schedule.CreatedAt = now
	schedule.UpdatedAt = now
	defaultDisplayName(schedule)
	slog.Info("store: creating schedule", "id", schedule.ID, "container", schedule.ContainerName, "stack_name", schedule.StackName, "tag_id", schedule.TagID, "start_cron", schedule.StartCron, "stop_cron", schedule.StopCron, "on_demand_enabled", schedule.OnDemandEnabled)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO schedules (id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		schedule.ID, schedule.ContainerName, schedule.DisplayName, schedule.StackName,
		schedule.StartCron, schedule.StopCron, schedule.Enabled,
		schedule.OnDemandEnabled, schedule.OnDemandURL, schedule.IdleTimeoutSec, schedule.StartupDelaySec,
		schedule.TagID, schedule.CreatedAt, schedule.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return schedule, nil
}

func (s *Store) GetSchedule(ctx context.Context, id string) (*models.Schedule, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at
		FROM schedules WHERE id = ?`, id)
	return scanSchedule(row)
}

func (s *Store) ListSchedules(ctx context.Context) ([]models.Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at
		FROM schedules ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var schedules []models.Schedule
	for rows.Next() {
		sched, err := scanScheduleFromRows(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, *sched)
	}
	return schedules, rows.Err()
}

func (s *Store) UpdateSchedule(ctx context.Context, schedule *models.Schedule) (*models.Schedule, error) {
	schedule.UpdatedAt = time.Now().UTC()
	defaultDisplayName(schedule)
	_, err := s.db.ExecContext(ctx, `
		UPDATE schedules SET container_name=?, display_name=?, stack_name=?, start_cron=?, stop_cron=?, enabled=?, on_demand_enabled=?, on_demand_url=?, idle_timeout_sec=?, startup_delay_sec=?, tag_id=?, updated_at=?
		WHERE id=?`,
		schedule.ContainerName, schedule.DisplayName, schedule.StackName,
		schedule.StartCron, schedule.StopCron, schedule.Enabled,
		schedule.OnDemandEnabled, schedule.OnDemandURL, schedule.IdleTimeoutSec, schedule.StartupDelaySec,
		schedule.TagID, schedule.UpdatedAt, schedule.ID,
	)
	if err != nil {
		return nil, err
	}
	return schedule, nil
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM schedules WHERE id = ?", id)
	return err
}

func (s *Store) ToggleSchedule(ctx context.Context, id string) (*models.Schedule, error) {
	sched, err := s.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.SetScheduleEnabled(ctx, id, !sched.Enabled)
}

// SetScheduleEnabled sets a schedule's enabled flag to the given value.
// It is idempotent: setting the current value is not an error.
func (s *Store) SetScheduleEnabled(ctx context.Context, id string, enabled bool) (*models.Schedule, error) {
	sched, err := s.GetSchedule(ctx, id)
	if err != nil {
		return nil, err
	}
	sched.Enabled = enabled
	return s.UpdateSchedule(ctx, sched)
}

func (s *Store) ListSchedulesByTag(ctx context.Context, tagID string) ([]models.Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at
		FROM schedules WHERE tag_id = ? ORDER BY created_at`, tagID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var schedules []models.Schedule
	for rows.Next() {
		sched, err := scanScheduleFromRows(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, *sched)
	}
	return schedules, rows.Err()
}

func (s *Store) GetOnDemandSchedule(ctx context.Context, containerName string) (*models.Schedule, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at
		FROM schedules WHERE container_name = ? AND on_demand_enabled = TRUE`, containerName)
	sched, err := scanSchedule(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("get on-demand schedule for container %q: %w", containerName, sql.ErrNoRows)
		}
		return nil, err
	}
	return sched, nil
}

func (s *Store) GetScheduleByTagAndContainer(ctx context.Context, tagID, containerName string) (*models.Schedule, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, container_name, display_name, stack_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, idle_timeout_sec, startup_delay_sec, tag_id, created_at, updated_at
		FROM schedules WHERE tag_id = ? AND container_name = ?`, tagID, containerName)
	return scanSchedule(row)
}

func scanSchedule(row *sql.Row) (*models.Schedule, error) {
	var sched models.Schedule
	var tagID sql.NullString
	err := row.Scan(&sched.ID, &sched.ContainerName, &sched.DisplayName, &sched.StackName,
		&sched.StartCron, &sched.StopCron, &sched.Enabled, &sched.OnDemandEnabled,
		&sched.OnDemandURL, &sched.IdleTimeoutSec, &sched.StartupDelaySec, &tagID, &sched.CreatedAt, &sched.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if tagID.Valid {
		sched.TagID = &tagID.String
	}
	return &sched, nil
}

func scanScheduleFromRows(rows *sql.Rows) (*models.Schedule, error) {
	var sched models.Schedule
	var tagID sql.NullString
	err := rows.Scan(&sched.ID, &sched.ContainerName, &sched.DisplayName, &sched.StackName,
		&sched.StartCron, &sched.StopCron, &sched.Enabled, &sched.OnDemandEnabled,
		&sched.OnDemandURL, &sched.IdleTimeoutSec, &sched.StartupDelaySec, &tagID, &sched.CreatedAt, &sched.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if tagID.Valid {
		sched.TagID = &tagID.String
	}
	return &sched, nil
}

// --- Tag CRUD ---

func (s *Store) CreateTag(ctx context.Context, tag *models.Tag) (*models.Tag, error) {
	now := time.Now().UTC()
	tag.ID = uuid.New().String()
	tag.CreatedAt = now
	tag.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tags (id, name, start_cron, stop_cron, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tag.ID, tag.Name, tag.StartCron, tag.StopCron, tag.Enabled,
		tag.CreatedAt, tag.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return tag, nil
}

func (s *Store) GetTag(ctx context.Context, id string) (*models.Tag, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, start_cron, stop_cron, enabled, created_at, updated_at
		FROM tags WHERE id = ?`, id)
	return scanTag(row)
}

func (s *Store) GetTagByName(ctx context.Context, name string) (*models.Tag, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, start_cron, stop_cron, enabled, created_at, updated_at
		FROM tags WHERE name = ?`, name)
	return scanTag(row)
}

func (s *Store) ListTags(ctx context.Context) ([]models.Tag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, start_cron, stop_cron, enabled, created_at, updated_at
		FROM tags ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tags []models.Tag
	for rows.Next() {
		var tag models.Tag
		if err := rows.Scan(&tag.ID, &tag.Name, &tag.StartCron, &tag.StopCron, &tag.Enabled, &tag.CreatedAt, &tag.UpdatedAt); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

func (s *Store) UpdateTag(ctx context.Context, tag *models.Tag) (*models.Tag, error) {
	tag.UpdatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tags SET name=?, start_cron=?, stop_cron=?, enabled=?, updated_at=?
		WHERE id=?`,
		tag.Name, tag.StartCron, tag.StopCron, tag.Enabled, tag.UpdatedAt, tag.ID,
	)
	if err != nil {
		return nil, err
	}
	return tag, nil
}

func (s *Store) DeleteTag(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM schedules WHERE tag_id = ?", id); err != nil {
		tx.Rollback()
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM tags WHERE id = ?", id); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func scanTag(row *sql.Row) (*models.Tag, error) {
	var tag models.Tag
	err := row.Scan(&tag.ID, &tag.Name, &tag.StartCron, &tag.StopCron, &tag.Enabled, &tag.CreatedAt, &tag.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &tag, nil
}

// --- Stack CRUD ---

func (s *Store) CreateStack(ctx context.Context, stack *models.Stack) (*models.Stack, error) {
	now := time.Now().UTC()
	stack.ID = uuid.New().String()
	stack.CreatedAt = now
	stack.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO stacks (id, name, display_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, primary_container, idle_timeout_sec, startup_delay_sec, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		stack.ID, stack.Name, stack.DisplayName, stack.StartCron, stack.StopCron,
		stack.Enabled, stack.OnDemandEnabled, stack.OnDemandURL, stack.PrimaryContainer,
		stack.IdleTimeoutSec, stack.StartupDelaySec, stack.CreatedAt, stack.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return stack, nil
}

func (s *Store) GetStack(ctx context.Context, id string) (*models.Stack, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, display_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, primary_container, idle_timeout_sec, startup_delay_sec, created_at, updated_at
		FROM stacks WHERE id = ?`, id)
	return scanStack(row)
}

func (s *Store) GetStackByName(ctx context.Context, name string) (*models.Stack, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, display_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, primary_container, idle_timeout_sec, startup_delay_sec, created_at, updated_at
		FROM stacks WHERE name = ?`, name)
	return scanStack(row)
}

func (s *Store) ListStacks(ctx context.Context) ([]models.Stack, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, display_name, start_cron, stop_cron, enabled, on_demand_enabled, on_demand_url, primary_container, idle_timeout_sec, startup_delay_sec, created_at, updated_at
		FROM stacks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stacks []models.Stack
	for rows.Next() {
		var st models.Stack
		if err := rows.Scan(&st.ID, &st.Name, &st.DisplayName, &st.StartCron, &st.StopCron,
			&st.Enabled, &st.OnDemandEnabled, &st.OnDemandURL, &st.PrimaryContainer,
			&st.IdleTimeoutSec, &st.StartupDelaySec, &st.CreatedAt, &st.UpdatedAt); err != nil {
			return nil, err
		}
		stacks = append(stacks, st)
	}
	return stacks, rows.Err()
}

func (s *Store) UpdateStack(ctx context.Context, stack *models.Stack) (*models.Stack, error) {
	stack.UpdatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE stacks SET name=?, display_name=?, start_cron=?, stop_cron=?, enabled=?, on_demand_enabled=?, on_demand_url=?, primary_container=?, idle_timeout_sec=?, startup_delay_sec=?, updated_at=?
		WHERE id=?`,
		stack.Name, stack.DisplayName, stack.StartCron, stack.StopCron,
		stack.Enabled, stack.OnDemandEnabled, stack.OnDemandURL, stack.PrimaryContainer,
		stack.IdleTimeoutSec, stack.StartupDelaySec, stack.UpdatedAt, stack.ID,
	)
	if err != nil {
		return nil, err
	}
	return stack, nil
}

func (s *Store) DeleteStack(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM stacks WHERE id = ?", id)
	return err
}

func (s *Store) ToggleStack(ctx context.Context, id string) (*models.Stack, error) {
	stack, err := s.GetStack(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.SetStackEnabled(ctx, id, !stack.Enabled)
}

// SetStackEnabled sets a stack's enabled flag to the given value.
// It is idempotent: setting the current value is not an error.
func (s *Store) SetStackEnabled(ctx context.Context, id string, enabled bool) (*models.Stack, error) {
	stack, err := s.GetStack(ctx, id)
	if err != nil {
		return nil, err
	}
	stack.Enabled = enabled
	return s.UpdateStack(ctx, stack)
}

func scanStack(row *sql.Row) (*models.Stack, error) {
	var st models.Stack
	err := row.Scan(&st.ID, &st.Name, &st.DisplayName, &st.StartCron, &st.StopCron,
		&st.Enabled, &st.OnDemandEnabled, &st.OnDemandURL, &st.PrimaryContainer,
		&st.IdleTimeoutSec, &st.StartupDelaySec, &st.CreatedAt, &st.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// --- User CRUD ---

const userColumns = `id, username, password_hash, role, oidc_subject, created_at, updated_at`

func scanUser(row *sql.Row) (*models.User, error) {
	u := &models.User{}
	var role string
	var oidcSubj sql.NullString
	if err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &role, &oidcSubj, &u.CreatedAt, &u.UpdatedAt); err != nil {
		return nil, err
	}
	u.Role = models.Role(role)
	u.OIDCSubject = oidcSubj.String
	return u, nil
}

func scanUserFromRows(rows *sql.Rows) (*models.User, error) {
	u := &models.User{}
	var role string
	var oidcSubj sql.NullString
	if err := rows.Scan(&u.ID, &u.Username, &u.PasswordHash, &role, &oidcSubj, &u.CreatedAt, &u.UpdatedAt); err != nil {
		return nil, err
	}
	u.Role = models.Role(role)
	u.OIDCSubject = oidcSubj.String
	return u, nil
}

func (s *Store) CreateUser(ctx context.Context, u *models.User) (*models.User, error) {
	id := uuid.New().String()
	now := time.Now().UTC()
	oidcSubj := sql.NullString{String: u.OIDCSubject, Valid: u.OIDCSubject != ""}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, username, password_hash, role, oidc_subject, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, u.Username, u.PasswordHash, string(u.Role), oidcSubj, now, now,
	)
	if err != nil {
		return nil, err
	}
	result := *u
	result.ID = id
	result.CreatedAt = now
	result.UpdatedAt = now
	return &result, nil
}

func (s *Store) GetUserByID(ctx context.Context, id string) (*models.User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (*models.User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE username = ?`, username))
}

func (s *Store) GetUserByOIDCSubject(ctx context.Context, subject string) (*models.User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE oidc_subject = ?`, subject))
}

func (s *Store) ListUsers(ctx context.Context) ([]*models.User, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*models.User
	for rows.Next() {
		u, err := scanUserFromRows(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *Store) UpdateUser(ctx context.Context, u *models.User) error {
	oidcSubj := sql.NullString{String: u.OIDCSubject, Valid: u.OIDCSubject != ""}
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET username = ?, password_hash = ?, role = ?, oidc_subject = ?, updated_at = ?
		 WHERE id = ?`,
		u.Username, u.PasswordHash, string(u.Role), oidcSubj, time.Now().UTC(), u.ID,
	)
	return err
}

func (s *Store) DeleteUser(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

func (s *Store) LinkOIDCAccount(ctx context.Context, targetUserID, sourceUserID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var targetOIDC sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT oidc_subject FROM users WHERE id = ?`, targetUserID,
	).Scan(&targetOIDC)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("target user not found")
		}
		return err
	}
	if targetOIDC.Valid && targetOIDC.String != "" {
		return fmt.Errorf("target user already has an OIDC account linked")
	}

	var sourceOIDC sql.NullString
	var sourceRole string
	err = tx.QueryRowContext(ctx,
		`SELECT oidc_subject, role FROM users WHERE id = ?`, sourceUserID,
	).Scan(&sourceOIDC, &sourceRole)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("source user not found")
		}
		return err
	}
	if !sourceOIDC.Valid || sourceOIDC.String == "" {
		return fmt.Errorf("source user has no OIDC account to link")
	}

	if models.Role(sourceRole) == models.RoleAdmin {
		var adminCount int
		err = tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&adminCount)
		if err != nil {
			return err
		}
		if adminCount <= 1 {
			return fmt.Errorf("cannot delete last admin account")
		}
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE users SET oidc_subject = NULL WHERE id = ?`, sourceUserID,
	)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE users SET oidc_subject = ?, updated_at = ? WHERE id = ?`,
		sourceOIDC.String, time.Now().UTC(), targetUserID,
	)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, sourceUserID)
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, targetUserID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	return n, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
}

func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	return n, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&n)
}

// --- Session CRUD ---

func (s *Store) CreateSession(ctx context.Context, sess *models.Session) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		sess.Token, sess.UserID, sess.ExpiresAt, sess.CreatedAt,
	)
	return err
}

func (s *Store) GetSessionWithUser(ctx context.Context, token string) (*models.Session, *models.User, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT s.token, s.user_id, s.expires_at, s.created_at,
		       u.id, u.username, u.password_hash, u.role, u.oidc_subject, u.created_at, u.updated_at
		FROM sessions s
		JOIN users u ON s.user_id = u.id
		WHERE s.token = ?`, token)

	sess := &models.Session{}
	u := &models.User{}
	var role string
	var oidcSubj sql.NullString
	err := row.Scan(
		&sess.Token, &sess.UserID, &sess.ExpiresAt, &sess.CreatedAt,
		&u.ID, &u.Username, &u.PasswordHash, &role, &oidcSubj, &u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, nil, err
	}
	u.Role = models.Role(role)
	u.OIDCSubject = oidcSubj.String
	return sess, u, nil
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, token)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, time.Now().UTC())
	return err
}

func (s *Store) DeleteSessionsByUserID(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// --- Log rule CRUD ---

const logRuleColumns = `id, container_name, pattern, match_type, enabled, cooldown_sec, disabled_reason, last_matched_at, created_at, updated_at`

func scanLogRule(row interface{ Scan(...any) error }) (*models.LogRule, error) {
	var r models.LogRule
	if err := row.Scan(&r.ID, &r.ContainerName, &r.Pattern, &r.MatchType, &r.Enabled,
		&r.CooldownSec, &r.DisabledReason, &r.LastMatchedAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) CreateLogRule(ctx context.Context, r *models.LogRule) (*models.LogRule, error) {
	now := time.Now().UTC()
	r.ID = uuid.New().String()
	r.CreatedAt = now
	r.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO log_rules (id, container_name, pattern, match_type, enabled, cooldown_sec, disabled_reason, last_matched_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ContainerName, r.Pattern, r.MatchType, r.Enabled, r.CooldownSec,
		r.DisabledReason, r.LastMatchedAt, r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) GetLogRule(ctx context.Context, id string) (*models.LogRule, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+logRuleColumns+` FROM log_rules WHERE id = ?`, id)
	return scanLogRule(row)
}

func (s *Store) ListLogRules(ctx context.Context) ([]models.LogRule, error) {
	return s.queryLogRules(ctx, `SELECT `+logRuleColumns+` FROM log_rules ORDER BY created_at`)
}

func (s *Store) ListEnabledLogRules(ctx context.Context) ([]models.LogRule, error) {
	return s.queryLogRules(ctx, `SELECT `+logRuleColumns+` FROM log_rules WHERE enabled = 1 ORDER BY created_at`)
}

func (s *Store) queryLogRules(ctx context.Context, query string, args ...any) ([]models.LogRule, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []models.LogRule
	for rows.Next() {
		r, err := scanLogRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, *r)
	}
	return rules, rows.Err()
}

func (s *Store) UpdateLogRule(ctx context.Context, r *models.LogRule) (*models.LogRule, error) {
	r.UpdatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		UPDATE log_rules SET container_name=?, pattern=?, match_type=?, enabled=?, cooldown_sec=?, disabled_reason=?, last_matched_at=?, updated_at=?
		WHERE id=?`,
		r.ContainerName, r.Pattern, r.MatchType, r.Enabled, r.CooldownSec,
		r.DisabledReason, r.LastMatchedAt, r.UpdatedAt, r.ID)
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) DeleteLogRule(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM log_rules WHERE id = ?`, id)
	return err
}

func (s *Store) ToggleLogRule(ctx context.Context, id string) (*models.LogRule, error) {
	r, err := s.GetLogRule(ctx, id)
	if err != nil {
		return nil, err
	}
	r.Enabled = !r.Enabled
	if r.Enabled {
		r.DisabledReason = nil // re-enabling clears the breaker reason
	}
	return s.UpdateLogRule(ctx, r)
}

func (s *Store) SetLogRuleDisabled(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE log_rules SET enabled=0, disabled_reason=?, updated_at=? WHERE id=?`,
		reason, time.Now().UTC(), id)
	return err
}

func (s *Store) TouchLogRuleMatched(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE log_rules SET last_matched_at=?, updated_at=? WHERE id=?`,
		at.UTC(), time.Now().UTC(), id)
	return err
}
