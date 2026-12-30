package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Nodes are the node names the project's workloads may run on (empty = any).
	Nodes []string `json:"nodes"`
	// RollbackWindow is how many of each service's latest revisions keep
	// their images through registry cleanup (Phase 15a).
	RollbackWindow int       `json:"rollbackWindow"`
	CreatedAt      time.Time `json:"createdAt"`
	// Deleting: the project goes once its environments are gone (15d).
	Deleting bool `json:"deleting"`
	// HomeRegion is where the project's services run (Phase 30b; "" = no
	// preference).
	HomeRegion string `json:"homeRegion"`
	// IngressNodes serve the project's public traffic, by name, in order
	// (empty = the controller and edge pools, D22). IngressMove is the
	// previous ingress, still serving while DNS moves.
	IngressNodes []string     `json:"ingressNodes"`
	IngressMove  *IngressMove `json:"ingressMove,omitempty"`
}

// IngressMove is a project's ingress change in progress (Phase 23): the
// previous ingress keeps serving each custom domain until its DNS points
// at the new one.
type IngressMove struct {
	From []string `json:"from"` // previous ingress nodes (empty = the controller)
	// FromController: the controller was a previous ingress too (the
	// ingress changed again during a move).
	FromController bool      `json:"fromController,omitempty"`
	Moved          []string  `json:"moved"` // custom domains whose DNS has moved
	StartedAt      time.Time `json:"startedAt"`
}

type Environment struct {
	ID        string            `json:"id"`
	ProjectID string            `json:"projectId"`
	Name      string            `json:"name"`
	SharedEnv map[string]string `json:"sharedEnv"`
	CreatedAt time.Time         `json:"createdAt"`
	// AutoDeploy lets builds deploy themselves (Phase 15d; the Git source's
	// own switch applies too).
	AutoDeploy bool `json:"autoDeploy"`
	// Lock, when set, blocks deployments other than rollbacks and cancels.
	Lock     *DeployLock `json:"lock"`
	Deleting bool        `json:"deleting"`
}

// DeployLock is why an environment takes no deployments, and since when.
type DeployLock struct {
	Reason string    `json:"reason"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
}

const envCols = `SELECT id, project_id, name, shared_env, created_at, auto_deploy, lock_reason, locked_by, locked_at, deleting FROM environments`

func scanEnv(r scanner) (Environment, error) {
	var e Environment
	var shared, reason, by string
	var at int64
	var lockedAt sql.NullInt64
	if err := r.Scan(&e.ID, &e.ProjectID, &e.Name, &shared, &at, &e.AutoDeploy, &reason, &by, &lockedAt, &e.Deleting); err != nil {
		return e, err
	}
	e.CreatedAt = time.Unix(at, 0).UTC()
	if reason != "" {
		e.Lock = &DeployLock{Reason: reason, By: by}
		if lockedAt.Valid {
			e.Lock.At = time.Unix(lockedAt.Int64, 0).UTC()
		}
	}
	err := json.Unmarshal([]byte(shared), &e.SharedEnv)
	return e, err
}

type Service struct {
	ID            string
	EnvironmentID string
	Project       string // names, joined in
	Environment   string
	Name          string
	Revision      int
	DesiredCount  int
	Deleting      bool
	Status        string
	// Held: the first deployment waits on its pre-deploy jobs, so no task
	// runs yet.
	Held      bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

type TaskDefinition struct {
	ServiceID string
	Revision  int
	Spec      string // JSON
	CreatedAt time.Time
	CreatedBy string
}

// Task states.
const (
	TaskPending  = "pending"
	TaskPulling  = "pulling"
	TaskStarting = "starting"
	TaskRunning  = "running"
	TaskExited   = "exited"
	TaskFailed   = "failed"
	TaskStopped  = "stopped"
	TaskLost     = "lost"
)

type Task struct {
	ID          string
	ServiceID   string
	Revision    int
	NodeID      string
	Desired     string // running | stopped
	State       string
	IP          string
	ContainerID string
	Health      string
	ExitCode    int
	Error       string
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
	UpdatedAt   time.Time
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ── projects and environments ───────────────────────────────────────────────

// CreateProject creates a project with one environment, in one transaction.
func (s *Store) CreateProject(ctx context.Context, p Project, env Environment) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, description, home_region, created_at) VALUES (?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Description, p.HomeRegion, p.CreatedAt.Unix()); isUnique(err) {
		return ErrNameTaken
	} else if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO environments (id, project_id, name, created_at) VALUES (?, ?, ?, ?)`,
		env.ID, p.ID, env.Name, env.CreatedAt.Unix()); err != nil {
		return err
	}
	if err := createDefaultGroup(ctx, tx, "sg_"+randHex(8), p.ID, p.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT id, name, description, nodes, rollback_window, created_at, deleting, ingress_nodes, ingress_move, home_region FROM projects ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		var at int64
		var nodes, ingress, move string
		if err := rows.Scan(&p.ID, &p.Name, &p.Description, &nodes, &p.RollbackWindow, &at, &p.Deleting, &ingress, &move, &p.HomeRegion); err != nil {
			return nil, err
		}
		p.Nodes = parseNodes(nodes)
		p.IngressNodes, p.IngressMove = parseNodes(ingress), parseMove(move)
		p.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ProjectByName(ctx context.Context, name string) (Project, error) {
	return s.project(ctx, `name = ?`, name)
}

func (s *Store) ProjectByID(ctx context.Context, id string) (Project, error) {
	return s.project(ctx, `id = ?`, id)
}

func (s *Store) project(ctx context.Context, where string, arg any) (Project, error) {
	var p Project
	var at int64
	var nodes, ingress, move string
	err := s.R.QueryRowContext(ctx, `SELECT id, name, description, nodes, rollback_window, created_at, deleting, ingress_nodes, ingress_move, home_region FROM projects WHERE `+where, arg).Scan(&p.ID, &p.Name, &p.Description, &nodes, &p.RollbackWindow, &at, &p.Deleting, &ingress, &move, &p.HomeRegion)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	p.Nodes = parseNodes(nodes)
	p.IngressNodes, p.IngressMove = parseNodes(ingress), parseMove(move)
	p.CreatedAt = time.Unix(at, 0).UTC()
	return p, err
}

// MaxRollbackWindow is the most revisions a project may keep images for
// (task definitions beyond the GC retention are gone anyway).
const MaxRollbackWindow = 50

// UpdateProjectSettings sets a project's description and rollback window.
func (s *Store) UpdateProjectSettings(ctx context.Context, id, description string, rollbackWindow int) error {
	res, err := s.W.ExecContext(ctx, `UPDATE projects SET description = ?, rollback_window = ? WHERE id = ?`, description, rollbackWindow, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetProjectHomeRegion sets where the project's services run ("" = anywhere).
func (s *Store) SetProjectHomeRegion(ctx context.Context, id, region string) error {
	res, err := s.W.ExecContext(ctx, `UPDATE projects SET home_region = ? WHERE id = ?`, region, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetProjectNodes sets the nodes a project's workloads may run on (nil = any).
func (s *Store) SetProjectNodes(ctx context.Context, id string, nodes []string) error {
	if nodes == nil {
		nodes = []string{}
	}
	b, _ := json.Marshal(nodes)
	res, err := s.W.ExecContext(ctx, `UPDATE projects SET nodes = ? WHERE id = ?`, string(b), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetProjectIngress sets the nodes serving a project's public traffic (nil =
// the controller) and the move from the previous ingress (nil = settled).
func (s *Store) SetProjectIngress(ctx context.Context, id string, nodes []string, move *IngressMove) error {
	if nodes == nil {
		nodes = []string{}
	}
	b, _ := json.Marshal(nodes)
	m := ""
	if move != nil {
		mb, _ := json.Marshal(move)
		m = string(mb)
	}
	res, err := s.W.ExecContext(ctx, `UPDATE projects SET ingress_nodes = ?, ingress_move = ? WHERE id = ?`, string(b), m, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func parseMove(s string) *IngressMove {
	if s == "" {
		return nil
	}
	var m IngressMove
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	if m.From == nil {
		m.From = []string{}
	}
	if m.Moved == nil {
		m.Moved = []string{}
	}
	return &m
}

func parseNodes(s string) []string {
	out := []string{}
	_ = json.Unmarshal([]byte(s), &out)
	return out
}

// ErrNotEmpty means the resource still has children.
var ErrNotEmpty = errors.New("not empty")

// DeleteProject removes a project without services.
func (s *Store) DeleteProject(ctx context.Context, id string) error {
	var n int
	// Databases too: deleting their rows would leave their members running.
	if err := s.R.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM services sv JOIN environments e ON e.id = sv.environment_id WHERE e.project_id = ?)
		+ (SELECT count(*) FROM databases d JOIN environments e ON e.id = d.environment_id WHERE e.project_id = ?)`, id, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrNotEmpty
	}
	res, err := s.W.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreateEnvironment(ctx context.Context, e Environment) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO environments (id, project_id, name, created_at) VALUES (?, ?, ?, ?)`,
		e.ID, e.ProjectID, e.Name, e.CreatedAt.Unix())
	if isUnique(err) {
		return ErrNameTaken
	}
	return err
}

func (s *Store) ListEnvironments(ctx context.Context, projectID string) ([]Environment, error) {
	rows, err := s.R.QueryContext(ctx, envCols+` WHERE project_id = ? ORDER BY created_at`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Environment
	for rows.Next() {
		e, err := scanEnv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) EnvironmentByName(ctx context.Context, projectID, name string) (Environment, error) {
	e, err := scanEnv(s.R.QueryRowContext(ctx, envCols+` WHERE project_id = ? AND name = ?`, projectID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}

func (s *Store) EnvironmentByID(ctx context.Context, id string) (Environment, error) {
	e, err := scanEnv(s.R.QueryRowContext(ctx, envCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	return e, err
}

// SetSharedEnv replaces an environment's shared variables.
func (s *Store) SetSharedEnv(ctx context.Context, envID string, vars map[string]string) error {
	if vars == nil {
		vars = map[string]string{}
	}
	b, err := json.Marshal(vars)
	if err != nil {
		return err
	}
	res, err := s.W.ExecContext(ctx, `UPDATE environments SET shared_env = ? WHERE id = ?`, string(b), envID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteEnvironment(ctx context.Context, id string) error {
	var n int
	if err := s.R.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM services WHERE environment_id = ?) + (SELECT count(*) FROM databases WHERE environment_id = ?)`,
		id, id).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrNotEmpty
	}
	_, err := s.W.ExecContext(ctx, `DELETE FROM environments WHERE id = ?`, id)
	return err
}

// SetEnvironmentPolicy sets an environment's auto-deploy switch and deploy
// lock (lock nil: unlocked).
func (s *Store) SetEnvironmentPolicy(ctx context.Context, id string, autoDeploy bool, lock *DeployLock) error {
	reason, by := "", ""
	var at any
	if lock != nil {
		reason, by, at = lock.Reason, lock.By, lock.At.Unix()
	}
	res, err := s.W.ExecContext(ctx, `UPDATE environments SET auto_deploy = ?, lock_reason = ?, locked_by = ?, locked_at = ? WHERE id = ?`,
		autoDeploy, reason, by, at, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnvironmentContents counts what is left in an environment.
func (s *Store) EnvironmentContents(ctx context.Context, id string) (services int, databases []string, err error) {
	if err = s.R.QueryRowContext(ctx, `SELECT count(*) FROM services WHERE environment_id = ?`, id).Scan(&services); err != nil {
		return
	}
	rows, err := s.R.QueryContext(ctx, `SELECT name FROM databases WHERE environment_id = ? ORDER BY name`, id)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err = rows.Scan(&n); err != nil {
			return
		}
		databases = append(databases, n)
	}
	return services, databases, rows.Err()
}

// MarkEnvironmentDeleting flags an environment to go once its services are
// gone; its jobs go at once (no new runs start).
func (s *Store) MarkEnvironmentDeleting(ctx context.Context, id string) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE environments SET deleting = 1 WHERE id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE environment_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// MarkProjectDeleting flags a project to go once its environments are gone.
func (s *Store) MarkProjectDeleting(ctx context.Context, id string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE projects SET deleting = 1 WHERE id = ?`, id)
	return err
}

// ── services ────────────────────────────────────────────────────────────────

const serviceCols = `SELECT sv.id, sv.environment_id, p.name, e.name, sv.name, sv.revision, sv.desired_count, sv.deleting, sv.status, sv.held, sv.created_at, sv.updated_at
	FROM services sv JOIN environments e ON e.id = sv.environment_id JOIN projects p ON p.id = e.project_id`

func scanService(r scanner) (Service, error) {
	var sv Service
	var created, updated int64
	err := r.Scan(&sv.ID, &sv.EnvironmentID, &sv.Project, &sv.Environment, &sv.Name, &sv.Revision, &sv.DesiredCount, &sv.Deleting, &sv.Status, &sv.Held, &created, &updated)
	sv.CreatedAt, sv.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return sv, err
}

func (s *Store) queryServices(ctx context.Context, where string, args ...any) ([]Service, error) {
	rows, err := s.R.QueryContext(ctx, serviceCols+" "+where+" ORDER BY p.name, e.name, sv.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Service
	for rows.Next() {
		sv, err := scanService(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sv)
	}
	return out, rows.Err()
}

func (s *Store) ListServices(ctx context.Context) ([]Service, error) { return s.queryServices(ctx, "") }

func (s *Store) ListServicesIn(ctx context.Context, environmentID string) ([]Service, error) {
	return s.queryServices(ctx, "WHERE sv.environment_id = ?", environmentID)
}

func (s *Store) ServiceByID(ctx context.Context, id string) (Service, error) {
	sv, err := scanService(s.R.QueryRowContext(ctx, serviceCols+" WHERE sv.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return sv, ErrNotFound
	}
	return sv, err
}

func (s *Store) ServiceByName(ctx context.Context, environmentID, name string) (Service, error) {
	sv, err := scanService(s.R.QueryRowContext(ctx, serviceCols+" WHERE sv.environment_id = ? AND sv.name = ?", environmentID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return sv, ErrNotFound
	}
	return sv, err
}

// CreateService creates a service with its first revision.
func (s *Store) CreateService(ctx context.Context, sv Service, spec string, createdBy string) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var dbs int // services and databases share DNS names
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM databases WHERE environment_id = ? AND name = ?`, sv.EnvironmentID, sv.Name).Scan(&dbs); err != nil {
		return err
	}
	if dbs > 0 {
		return ErrNameTaken
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO services (id, environment_id, name, revision, desired_count, held, created_at, updated_at) VALUES (?, ?, ?, 1, ?, ?, ?, ?)`,
		sv.ID, sv.EnvironmentID, sv.Name, sv.DesiredCount, sv.Held, sv.CreatedAt.Unix(), sv.CreatedAt.Unix()); isUnique(err) {
		return ErrNameTaken
	} else if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_definitions (service_id, revision, spec, created_at, created_by) VALUES (?, 1, ?, ?, ?)`,
		sv.ID, spec, sv.CreatedAt.Unix(), createdBy); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdateService records a new revision when spec differs from the current
// one, and sets the desired count. It returns the resulting revision.
func (s *Store) UpdateService(ctx context.Context, id, spec string, desired int, createdBy string, now time.Time) (int, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var rev int
	var cur string
	if err := tx.QueryRowContext(ctx, `SELECT sv.revision, td.spec FROM services sv JOIN task_definitions td ON td.service_id = sv.id AND td.revision = sv.revision WHERE sv.id = ?`, id).Scan(&rev, &cur); errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	} else if err != nil {
		return 0, err
	}
	if spec != "" && spec != cur {
		// After the newest revision, which may be one a pre-deploy job
		// never let become current.
		if err := tx.QueryRowContext(ctx, `SELECT max(revision) + 1 FROM task_definitions WHERE service_id = ?`, id).Scan(&rev); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_definitions (service_id, revision, spec, created_at, created_by) VALUES (?, ?, ?, ?, ?)`,
			id, rev, spec, now.Unix(), createdBy); err != nil {
			return 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE services SET revision = ?, desired_count = ?, updated_at = ? WHERE id = ?`, rev, desired, now.Unix(), id); err != nil {
		return 0, err
	}
	return rev, tx.Commit()
}

// ReleaseService lets a held service run its tasks.
func (s *Store) ReleaseService(ctx context.Context, id string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE services SET held = 0 WHERE id = ?`, id)
	return err
}

func (s *Store) SetServiceStatus(ctx context.Context, id, status string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE services SET status = ? WHERE id = ? AND status != ?`, status, id, status)
	return err
}

// MarkServiceDeleting scales the service to zero; the reconciler deletes it
// once its tasks are gone.
func (s *Store) MarkServiceDeleting(ctx context.Context, id string, now time.Time) error {
	res, err := s.W.ExecContext(ctx, `UPDATE services SET deleting = 1, desired_count = 0, updated_at = ? WHERE id = ?`, now.Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteService(ctx context.Context, id string) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, id); err != nil {
		return err
	}
	if err := replaceClaims(ctx, tx, PortOwnerService, id, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) TaskDefinition(ctx context.Context, serviceID string, revision int) (TaskDefinition, error) {
	td := TaskDefinition{ServiceID: serviceID, Revision: revision}
	var at int64
	err := s.R.QueryRowContext(ctx, `SELECT spec, created_at, created_by FROM task_definitions WHERE service_id = ? AND revision = ?`, serviceID, revision).
		Scan(&td.Spec, &at, &td.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return td, ErrNotFound
	}
	td.CreatedAt = time.Unix(at, 0).UTC()
	return td, err
}

func (s *Store) ListTaskDefinitions(ctx context.Context, serviceID string) ([]TaskDefinition, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT revision, spec, created_at, created_by FROM task_definitions WHERE service_id = ? ORDER BY revision DESC`, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskDefinition
	for rows.Next() {
		td := TaskDefinition{ServiceID: serviceID}
		var at int64
		if err := rows.Scan(&td.Revision, &td.Spec, &at, &td.CreatedBy); err != nil {
			return nil, err
		}
		td.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, td)
	}
	return out, rows.Err()
}

// ── tasks ───────────────────────────────────────────────────────────────────

const taskCols = `SELECT id, service_id, revision, coalesce(node_id, ''), desired, state, ip, container_id, health, exit_code, error,
	created_at, started_at, finished_at, updated_at FROM tasks`

func scanTask(r scanner) (Task, error) {
	var t Task
	var created, updated int64
	var started, finished sql.NullInt64
	err := r.Scan(&t.ID, &t.ServiceID, &t.Revision, &t.NodeID, &t.Desired, &t.State, &t.IP, &t.ContainerID, &t.Health, &t.ExitCode, &t.Error,
		&created, &started, &finished, &updated)
	t.CreatedAt, t.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	if started.Valid {
		v := time.Unix(started.Int64, 0).UTC()
		t.StartedAt = &v
	}
	if finished.Valid {
		v := time.Unix(finished.Int64, 0).UTC()
		t.FinishedAt = &v
	}
	return t, err
}

func (s *Store) queryTasks(ctx context.Context, where string, args ...any) ([]Task, error) {
	rows, err := s.R.QueryContext(ctx, taskCols+" "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ServiceTasks returns a service's tasks, newest first; history limits stopped ones.
func (s *Store) ServiceTasks(ctx context.Context, serviceID string, history int) ([]Task, error) {
	return s.queryTasks(ctx, `WHERE service_id = ? AND (desired = 'running' OR id IN (
		SELECT id FROM tasks WHERE service_id = ? AND desired = 'stopped' ORDER BY created_at DESC LIMIT ?)) ORDER BY created_at DESC`,
		serviceID, serviceID, history)
}

func (s *Store) NodeTasks(ctx context.Context, nodeID string) ([]Task, error) {
	return s.queryTasks(ctx, `WHERE node_id = ? AND (desired = 'running' OR state NOT IN ('stopped', 'lost', 'exited', 'failed')) ORDER BY created_at`, nodeID)
}

func (s *Store) ActiveTasks(ctx context.Context) ([]Task, error) {
	return s.queryTasks(ctx, `WHERE desired = 'running' OR state NOT IN ('stopped', 'lost', 'exited', 'failed') ORDER BY created_at`)
}

func (s *Store) TaskByID(ctx context.Context, id string) (Task, error) {
	t, err := scanTask(s.R.QueryRowContext(ctx, taskCols+" WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func (s *Store) CreateTask(ctx context.Context, t Task) error {
	var node any
	if t.NodeID != "" {
		node = t.NodeID
	}
	_, err := s.W.ExecContext(ctx,
		`INSERT INTO tasks (id, service_id, revision, node_id, desired, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ServiceID, t.Revision, node, t.Desired, t.State, t.CreatedAt.Unix(), t.CreatedAt.Unix())
	return err
}

// UpdateTaskStatus applies an agent report.
func (s *Store) UpdateTaskStatus(ctx context.Context, t Task) error {
	var started, finished any
	if t.StartedAt != nil {
		started = t.StartedAt.Unix()
	}
	if t.FinishedAt != nil {
		finished = t.FinishedAt.Unix()
	}
	_, err := s.W.ExecContext(ctx,
		`UPDATE tasks SET state = ?, ip = ?, container_id = ?, health = ?, exit_code = ?, error = ?,
		   started_at = coalesce(?, started_at), finished_at = coalesce(?, finished_at), updated_at = ? WHERE id = ?`,
		t.State, t.IP, t.ContainerID, t.Health, t.ExitCode, t.Error, started, finished, t.UpdatedAt.Unix(), t.ID)
	return err
}

// SetTaskDesired marks a task to be stopped (or a stopped one's final state).
func (s *Store) SetTaskDesired(ctx context.Context, id, desired, state string, now time.Time) error {
	if state == "" {
		_, err := s.W.ExecContext(ctx, `UPDATE tasks SET desired = ?, updated_at = ? WHERE id = ?`, desired, now.Unix(), id)
		return err
	}
	_, err := s.W.ExecContext(ctx, `UPDATE tasks SET desired = ?, state = ?, finished_at = coalesce(finished_at, ?), updated_at = ? WHERE id = ?`,
		desired, state, now.Unix(), now.Unix(), id)
	return err
}

// PruneTasks deletes stopped tasks beyond keep per service.
func (s *Store) PruneTasks(ctx context.Context, serviceID string, keep int) error {
	_, err := s.W.ExecContext(ctx, `DELETE FROM tasks WHERE service_id = ? AND desired = 'stopped' AND state IN ('stopped', 'lost', 'exited', 'failed')
		AND id NOT IN (SELECT id FROM tasks WHERE service_id = ? AND desired = 'stopped' ORDER BY created_at DESC LIMIT ?)`, serviceID, serviceID, keep)
	return err
}

// ── node scheduling ─────────────────────────────────────────────────────────

func (s *Store) SetNodeSchedulable(ctx context.Context, id string, on bool) error {
	// Allowing tasks again also ends a drain.
	res, err := s.W.ExecContext(ctx, `UPDATE nodes SET schedulable = ?, draining = CASE WHEN ? THEN 0 ELSE draining END WHERE id = ?`, on, on, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnsureServiceVIP returns the service's VIP index, allocating the lowest
// free one on first use.
func (s *Store) EnsureServiceVIP(ctx context.Context, serviceID string, pool IndexPool, cooldown time.Duration, now time.Time) (int, error) {
	var cur sql.NullInt64
	if err := s.R.QueryRowContext(ctx, `SELECT vip_index FROM services WHERE id = ?`, serviceID).Scan(&cur); errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	} else if err != nil {
		return 0, err
	}
	if cur.Valid {
		return int(cur.Int64), nil
	}
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	taken, err := takenVIPs(ctx, tx, cooldown, now) // shared with database VIPs
	if err != nil {
		return 0, err
	}
	for i := pool.Min; i <= pool.Max; i++ {
		if taken[i] || (pool.Skip != nil && pool.Skip(i)) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE services SET vip_index = ? WHERE id = ? AND vip_index IS NULL`, i, serviceID); err != nil {
			return 0, err
		}
		return i, tx.Commit()
	}
	return 0, ErrPoolExhausted
}

// ── custom domains ──────────────────────────────────────────────────────────

type Domain struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	Host      string `json:"host"`
	// Path is a path prefix ("" = the whole host); several services can
	// share a host by path.
	Path        string    `json:"path"`
	PortName    string    `json:"port"`
	StripPrefix bool      `json:"stripPrefix"`
	RedirectTo  string    `json:"redirectTo"` // answer with a 301 to this host instead
	CreatedAt   time.Time `json:"createdAt"`
}

func (s *Store) AddDomain(ctx context.Context, d Domain) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO domains (id, service_id, host, path, port_name, strip_prefix, redirect_to, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ServiceID, d.Host, d.Path, d.PortName, d.StripPrefix, d.RedirectTo, d.CreatedAt.Unix())
	if isUnique(err) {
		return ErrNameTaken
	}
	return err
}

// DeleteDomain removes a service's domain by ID, or every route of a host
// when ref is a host name.
func (s *Store) DeleteDomain(ctx context.Context, serviceID, ref string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM domains WHERE service_id = ? AND (id = ? OR host = ?)`, serviceID, ref, ref)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListDomains returns custom domains of one service ("" = all).
func (s *Store) ListDomains(ctx context.Context, serviceID string) ([]Domain, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT id, service_id, host, path, port_name, strip_prefix, redirect_to, created_at FROM domains
		WHERE ? = '' OR service_id = ? ORDER BY host, path`, serviceID, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Domain
	for rows.Next() {
		var d Domain
		var at int64
		if err := rows.Scan(&d.ID, &d.ServiceID, &d.Host, &d.Path, &d.PortName, &d.StripPrefix, &d.RedirectTo, &at); err != nil {
			return nil, err
		}
		d.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

// PortRouting is how one port of a service is reached (Phase 15c).
type PortRouting struct {
	ServiceID  string
	PortName   string
	Generated  bool     // http: the generated address is served
	Label      string   // http: replaces the generated name ("" = none)
	PublicPort int      // tcp/udp: the public port (0 = not public)
	Allow      []string // tcp/udp: client CIDRs (none = anyone)
	// PortMode is how the public port was picked: "auto" (from the range)
	// or "chosen" (given by the user, Phase 26).
	PortMode string
	// ProxyProtocol (tcp) sends the client's address to the app first.
	ProxyProtocol bool
	// TLS (tcp) is "" (raw bytes) or "terminate" (TLS at the load balancer).
	TLS string
}

// ListRouting returns the routing rows of one service ("" = all).
func (s *Store) ListRouting(ctx context.Context, serviceID string) ([]PortRouting, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT service_id, port_name, generated, coalesce(label, ''), coalesce(public_port, 0), allow,
		port_mode, proxy_protocol, tls
		FROM service_routing WHERE ? = '' OR service_id = ? ORDER BY service_id, port_name`, serviceID, serviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PortRouting
	for rows.Next() {
		var r PortRouting
		var allow string
		if err := rows.Scan(&r.ServiceID, &r.PortName, &r.Generated, &r.Label, &r.PublicPort, &allow, &r.PortMode, &r.ProxyProtocol, &r.TLS); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(allow), &r.Allow)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetRouting replaces a service's routing rows and its public port claims
// in one transaction. ErrNameTaken means a label belongs to another
// service; ErrPortTaken that a claimed port is held on one of its nodes.
func (s *Store) SetRouting(ctx context.Context, serviceID string, rs []PortRouting, claims []PortClaim) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM service_routing WHERE service_id = ?`, serviceID); err != nil {
		return err
	}
	for _, r := range rs {
		var label, port any
		if r.Label != "" {
			label = r.Label
		}
		if r.PublicPort > 0 {
			port = r.PublicPort
		}
		if r.Allow == nil {
			r.Allow = []string{}
		}
		if r.PortMode == "" {
			r.PortMode = PortAuto
		}
		allow, _ := json.Marshal(r.Allow)
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_routing (service_id, port_name, generated, label, public_port, allow, port_mode, proxy_protocol, tls)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			serviceID, r.PortName, r.Generated, label, port, string(allow), r.PortMode, r.ProxyProtocol, r.TLS); isUnique(err) {
			return ErrNameTaken
		} else if err != nil {
			return err
		}
	}
	if err := replaceClaims(ctx, tx, PortOwnerService, serviceID, claims); err != nil {
		return err
	}
	return tx.Commit()
}

// ── deployments ─────────────────────────────────────────────────────────────

// Deployment statuses.
const (
	DeployInProgress = "in_progress"
	DeploySucceeded  = "succeeded"
	DeployFailed     = "failed"
	DeployRolledBack = "rolled_back"
	DeploySuperseded = "superseded"
)

// Deployment triggers: what started a deployment.
const (
	TriggerManual       = "manual"
	TriggerGit          = "git"
	TriggerRollback     = "rollback"
	TriggerAutoRollback = "auto-rollback"
	TriggerVariables    = "variables"
	TriggerRedeploy     = "redeploy"
	TriggerConfig       = "config"
	// TriggerImage: a new push of the service's image tag (auto-deploy or
	// the deploy webhook).
	TriggerImage = "image"
)

// DeployCancelled marks a deployment stopped by a user.
const DeployCancelled = "cancelled"

type Deployment struct {
	ID         string     `json:"id"`
	ServiceID  string     `json:"serviceId"`
	FromRev    int        `json:"fromRevision"`
	ToRev      int        `json:"toRevision"`
	Status     string     `json:"status"`
	Failed     int        `json:"failedTasks"`
	Message    string     `json:"message"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
	Trigger    string     `json:"trigger"`
	Actor      string     `json:"actor"`
	BuildID    string     `json:"buildId,omitempty"`
	Image      string     `json:"image"`
	Changes    string     `json:"-"` // JSON, decoded by the workload package
}

// DeploymentEvent is one step of a deployment's timeline.
type DeploymentEvent struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Level   string    `json:"level"` // info | warn | error
	Node    string    `json:"node,omitempty"`
	TaskID  string    `json:"taskId,omitempty"`
	Message string    `json:"message"`
}

// MaxDeploymentEvents bounds one deployment's log (a crash-looping task
// would otherwise grow it without end).
const MaxDeploymentEvents = 2000

// StartDeployment supersedes any running deployment of the service and
// records a new one.
func (s *Store) StartDeployment(ctx context.Context, d Deployment) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO deployment_events (deployment_id, at, kind, message)
		SELECT id, ?, ?, ? FROM deployments WHERE service_id = ? AND status IN (?, ?)`,
		d.StartedAt.Unix(), DeploySuperseded, "a newer deployment replaced it", d.ServiceID, DeployInProgress, DeployWaitingHook); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE deployments SET status = ?, finished_at = ? WHERE service_id = ? AND status IN (?, ?)`,
		DeploySuperseded, d.StartedAt.Unix(), d.ServiceID, DeployInProgress, DeployWaitingHook); err != nil {
		return err
	}
	status := d.Status
	if status == "" {
		status = DeployInProgress
	}
	if d.Changes == "" {
		d.Changes = "[]"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO deployments (id, service_id, from_rev, to_rev, status, message, started_at, trigger, actor, build_id, image, changes)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.ServiceID, d.FromRev, d.ToRev, status, d.Message, d.StartedAt.Unix(), d.Trigger, d.Actor, d.BuildID, d.Image, d.Changes); err != nil {
		return err
	}
	return tx.Commit()
}

const deploymentCols = `SELECT id, service_id, from_rev, to_rev, status, failed, message, started_at, finished_at,
	trigger, actor, build_id, image, changes FROM deployments`

func scanDeployment(r scanner) (Deployment, error) {
	var d Deployment
	var started int64
	var finished sql.NullInt64
	err := r.Scan(&d.ID, &d.ServiceID, &d.FromRev, &d.ToRev, &d.Status, &d.Failed, &d.Message, &started, &finished,
		&d.Trigger, &d.Actor, &d.BuildID, &d.Image, &d.Changes)
	d.StartedAt = time.Unix(started, 0).UTC()
	if finished.Valid {
		t := time.Unix(finished.Int64, 0).UTC()
		d.FinishedAt = &t
	}
	return d, err
}

// ActiveDeployment returns the service's in-progress deployment.
func (s *Store) ActiveDeployment(ctx context.Context, serviceID string) (Deployment, error) {
	d, err := scanDeployment(s.R.QueryRowContext(ctx, deploymentCols+` WHERE service_id = ? AND status = ? ORDER BY started_at DESC LIMIT 1`, serviceID, DeployInProgress))
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

// ListDeployments returns a service's newest deployments, older than the
// deployment before names when set.
func (s *Store) ListDeployments(ctx context.Context, serviceID string, limit int, before string) ([]Deployment, error) {
	rows, err := s.R.QueryContext(ctx, deploymentCols+` WHERE service_id = ?
		AND (? = '' OR (started_at, rowid) < (SELECT started_at, rowid FROM deployments WHERE id = ?))
		ORDER BY started_at DESC, rowid DESC LIMIT ?`, serviceID, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ProjectDeployment is a deployment with its service's name and environment.
type ProjectDeployment struct {
	Deployment
	Service     string `json:"service"`
	Environment string `json:"environment"`
}

// DeploymentFilter narrows ListProjectDeployments.
type DeploymentFilter struct {
	EnvironmentID string
	Service       string // name
	Status        string
}

// ListProjectDeployments returns the newest deployments of every service in
// a project, older than the deployment before names when set.
func (s *Store) ListProjectDeployments(ctx context.Context, projectID string, f DeploymentFilter, limit int, before string) ([]ProjectDeployment, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT d.id, d.service_id, d.from_rev, d.to_rev, d.status, d.failed, d.message, d.started_at, d.finished_at,
		d.trigger, d.actor, d.build_id, d.image, d.changes, sv.name, e.name
		FROM deployments d JOIN services sv ON sv.id = d.service_id JOIN environments e ON e.id = sv.environment_id
		WHERE e.project_id = ? AND (? = '' OR e.id = ?) AND (? = '' OR sv.name = ?) AND (? = '' OR d.status = ?)
		AND (? = '' OR (d.started_at, d.rowid) < (SELECT started_at, rowid FROM deployments WHERE id = ?))
		ORDER BY d.started_at DESC, d.rowid DESC LIMIT ?`,
		projectID, f.EnvironmentID, f.EnvironmentID, f.Service, f.Service, f.Status, f.Status, before, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectDeployment
	for rows.Next() {
		var pd ProjectDeployment
		d := &pd.Deployment
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&d.ID, &d.ServiceID, &d.FromRev, &d.ToRev, &d.Status, &d.Failed, &d.Message, &started, &finished,
			&d.Trigger, &d.Actor, &d.BuildID, &d.Image, &d.Changes, &pd.Service, &pd.Environment); err != nil {
			return nil, err
		}
		d.StartedAt = time.Unix(started, 0).UTC()
		if finished.Valid {
			t := time.Unix(finished.Int64, 0).UTC()
			d.FinishedAt = &t
		}
		out = append(out, pd)
	}
	return out, rows.Err()
}

// AddDeploymentEvent appends a step to a deployment's timeline. Past
// MaxDeploymentEvents steps only terminal ones are kept, after one note that
// the log was cut.
func (s *Store) AddDeploymentEvent(ctx context.Context, depID string, e DeploymentEvent) error {
	if e.Level == "" {
		e.Level = "info"
	}
	var n int
	if err := s.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM deployment_events WHERE deployment_id = ?`, depID).Scan(&n); err != nil {
		return err
	}
	terminal := e.Kind == DeploySucceeded || e.Kind == DeployFailed || e.Kind == DeployRolledBack || e.Kind == DeployCancelled
	switch {
	case n == MaxDeploymentEvents && !terminal:
		e = DeploymentEvent{At: e.At, Kind: "truncated", Level: "warn", Message: fmt.Sprintf("more than %d steps: further task steps are not recorded", MaxDeploymentEvents)}
	case n > MaxDeploymentEvents && !terminal:
		return nil
	}
	_, err := s.W.ExecContext(ctx, `INSERT INTO deployment_events (deployment_id, at, at_ms, kind, level, node, task_id, message) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		depID, e.At.Unix(), e.At.UnixMilli(), e.Kind, e.Level, e.Node, e.TaskID, e.Message)
	return err
}

// DeploymentEvents returns a deployment's timeline, oldest first.
func (s *Store) DeploymentEvents(ctx context.Context, depID string) ([]DeploymentEvent, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT id, at, at_ms, kind, level, node, task_id, message FROM deployment_events WHERE deployment_id = ? ORDER BY id`, depID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeploymentEvent{}
	for rows.Next() {
		var e DeploymentEvent
		var at, atMs int64
		if err := rows.Scan(&e.ID, &at, &atMs, &e.Kind, &e.Level, &e.Node, &e.TaskID, &e.Message); err != nil {
			return nil, err
		}
		e.At = time.Unix(at, 0).UTC()
		if atMs > 0 {
			e.At = time.UnixMilli(atMs).UTC()
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeploymentOfRevision returns the newest deployment that rolled a service
// out to rev.
func (s *Store) DeploymentOfRevision(ctx context.Context, serviceID string, rev int) (Deployment, error) {
	var d Deployment
	var started int64
	var finished sql.NullInt64
	err := s.R.QueryRowContext(ctx, `SELECT id, status, started_at, finished_at FROM deployments WHERE service_id = ? AND to_rev = ?
		ORDER BY started_at DESC, rowid DESC LIMIT 1`, serviceID, rev).Scan(&d.ID, &d.Status, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	} else if err != nil {
		return d, err
	}
	d.ServiceID, d.ToRev, d.StartedAt = serviceID, rev, time.Unix(started, 0).UTC()
	if finished.Valid {
		t := time.Unix(finished.Int64, 0).UTC()
		d.FinishedAt = &t
	}
	return d, nil
}

// IncDeploymentFailures counts a failed task of the deployment's revision.
func (s *Store) IncDeploymentFailures(ctx context.Context, id string) (int, error) {
	var n int
	err := s.W.QueryRowContext(ctx, `UPDATE deployments SET failed = failed + 1 WHERE id = ? RETURNING failed`, id).Scan(&n)
	return n, err
}

func (s *Store) FinishDeployment(ctx context.Context, id, status, message string, now time.Time) error {
	// An empty message keeps the existing one (e.g. "automatic rollback: …").
	_, err := s.W.ExecContext(ctx, `UPDATE deployments SET status = ?, message = CASE WHEN ? = '' THEN message ELSE ? END, finished_at = ? WHERE id = ? AND status = ?`,
		status, message, message, now.Unix(), id, DeployInProgress)
	return err
}

// DrainNode stops new placements on the node and marks it draining.
func (s *Store) DrainNode(ctx context.Context, id string) error {
	res, err := s.W.ExecContext(ctx, `UPDATE nodes SET schedulable = 0, draining = 1 WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
