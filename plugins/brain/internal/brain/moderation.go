package brain

/*
Reporting and moderation of shared content (UGC policy; Microsoft Store / WinGet review, Dec 2026).

WHO MAY DO WHAT
  - any signed-in user REPORTS a shared brain or note that is not theirs (POST /api/reports): reason, details, reporter,
    target and time are stored; per-user rate limit; one open report per reporter and target.
  - a moderator (role "moderator") or an admin works the queue (GET /api/moderation/reports, …/{id}) and resolves a
    report: DISABLE (hidden from everyone except the content's owner, moderators and admins), REMOVE (hidden from everyone
    except moderators and admins) or DISMISS. RESTORE undoes a disable/remove (the outcome of an appeal).
  - the owner gets an in-app notice (and push) that names the appeal address; every step is a row of moderation_audit.

HOW "HIDDEN" IS ENFORCED — one rule, applied where every path already goes through:
  - brain level: Store.userAccess (session users, OAuth/MCP principals, the consent screen) and Store.CanRead/CanWrite
    (ACL tokens) consult brain_moderation; the lists (readableNamespaces, MyBrains) drop the brain; the public presentation
    links of the brain stop opening (presentations.resolve). The owner of a DISABLED brain may still read it (never write).
    Admin roles/tokens see everything.
  - note level: notes.moderation_status. The note's chunk memories are soft-invalidated and its graph node tombstoned —
    exactly like a delete — so recall, search, the graph and the memory explorer never return it, for MCP and REST alike.
    GET/list/sync/versions of the note itself answer 404 / a tombstone to everyone but its author, moderators and admins;
    a sync client (mobile/desktop) therefore deletes its local copy. The author's own recall does not return it either
    while it is disabled (its chunks are retired); RESTORE re-indexes it.
*/

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Moderation states (brain_moderation.status, notes.moderation_status).
const (
	ModDisabled = "disabled"
	ModRemoved  = "removed"
)

// Report reasons: the content guidelines of the Terms (section 7), so a report names the rule it says was broken.
var reportReasons = map[string]bool{
	"child_safety": true, "intimate_images": true, "violence": true, "hate": true, "harassment": true, "privacy": true,
	"fraud": true, "malware": true, "copyright": true, "illegal": true, "spam": true, "other": true,
	"sexual": true, // older clients
}

const (
	reportDetailsMax    = 2000
	reportsPerHour      = 5
	reportsPerDay       = 20
	moderationNoteMax   = 1000
	defaultAppealEmail  = "info@3x1.io"
	moderationQueueMax  = 200
	moderationAuditKeep = 500
)

// appealEmail is where an owner appeals a moderation decision (ZEKRA_APPEAL_EMAIL; the support address by default).
func appealEmail() string {
	if v := strings.TrimSpace(os.Getenv("ZEKRA_APPEAL_EMAIL")); v != "" {
		return v
	}
	return defaultAppealEmail
}

// isModeratorRole: moderators, and the admin roles, work the queue.
func isModeratorRole(roles []string) bool {
	for _, r := range roles {
		if r == "moderator" || r == "admin" || r == "owner" {
			return true
		}
	}
	return false
}

// ErrReportLimit is a reporter over the rate limit.
var ErrReportLimit = errors.New("too many reports; try again later")

// ErrOwnContent: you cannot report your own brain or note.
var ErrOwnContent = errors.New("you cannot report your own content")

// modUnknown is what brainModeration answers when it cannot tell (a database or scan error): every caller treats any
// non-empty status as "moderated", so a lookup fault closes the brain instead of reopening it.
const modUnknown = "unknown"

// brainModeration is the brain's moderation status: "" (no row), disabled, removed, or modUnknown on ANY lookup error other
// than "no row". It fails closed.
func (s *Store) brainModeration(ctx context.Context, ns string) string {
	if ns == "" {
		return ""
	}
	db, err := s.db(ctx)
	if err != nil {
		return modUnknown
	}
	var st string
	err = db.QueryRowContext(ctx, `SELECT status FROM brain_moderation WHERE namespace=$1`, ns).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		return modUnknown
	}
	return st
}

// moderatedBrainAccess applies the brain-level rule to an access decision (read, write) a user was about to get: the
// owner of a DISABLED brain keeps read access, nobody else does, and nobody writes.
func (s *Store) moderatedBrainAccess(ctx context.Context, ns, userID string, read, write bool) (bool, bool) {
	st := s.brainModeration(ctx, ns)
	if st == "" {
		return read, write
	}
	if st == ModDisabled && userID != "" {
		if role, _ := s.MemberRole(ctx, ns, userID); role == "owner" {
			return read, false
		}
	}
	return false, false
}

// noteSeenBy reports whether a viewer may see a moderated note: its author, a moderator or an admin (removed: moderators
// and admins only).
func noteSeenBy(n *Note, viewerID string, seeAll bool) bool {
	if n.ModerationStatus == "" || seeAll {
		return true
	}
	return n.ModerationStatus == ModDisabled && viewerID != "" && n.OwnerUserID == viewerID
}

// viewerOf returns the viewer's id and whether they see every moderated note (admins and moderators).
func (s *Service) viewerOf(r *http.Request) (string, bool) {
	c := s.identify(r)
	return c.userID, c.admin || isModeratorRole(c.roles)
}

// ---- model --------------------------------------------------------------------------

// Report is one row of content_reports.
type Report struct {
	ID         string     `json:"id"`
	TargetKind string     `json:"targetKind"`
	TargetID   string     `json:"targetId"`
	Namespace  string     `json:"namespace"`
	Reporter   string     `json:"reporter"`
	Reason     string     `json:"reason"`
	Details    string     `json:"details,omitempty"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"createdAt"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	ResolvedBy string     `json:"resolvedBy,omitempty"`
	Resolution string     `json:"resolutionNote,omitempty"`
	Duplicate  bool       `json:"duplicate,omitempty"`
	// Target is a short preview for the moderator (title / display name); only in the queue endpoints.
	Target *ReportTarget `json:"target,omitempty"`
}

// ReportTarget is what a moderator needs to judge a report.
type ReportTarget struct {
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Status    string `json:"moderation,omitempty"` // "" | disabled | removed
	Link      string `json:"link,omitempty"`
	Exists    bool   `json:"exists"`
	NoteCount int    `json:"notes,omitempty"`
}

// AuditRow is one entry of the moderation audit log.
type AuditRow struct {
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	Actor      string    `json:"actor"`
	Action     string    `json:"action"`
	TargetKind string    `json:"targetKind"`
	TargetID   string    `json:"targetId"`
	Namespace  string    `json:"namespace"`
	ReportID   string    `json:"reportId,omitempty"`
	Note       string    `json:"note,omitempty"`
}

const reportCols = `id::text, target_kind, target_id, namespace, reporter_user_id, reason, details, status, created_at,
	resolved_at, COALESCE(resolved_by,''), resolution_note`

func scanReport(row rowScanner) (*Report, error) {
	var r Report
	var res sql.NullTime
	if err := row.Scan(&r.ID, &r.TargetKind, &r.TargetID, &r.Namespace, &r.Reporter, &r.Reason, &r.Details, &r.Status,
		&r.CreatedAt, &res, &r.ResolvedBy, &r.Resolution); err != nil {
		return nil, err
	}
	if res.Valid {
		r.ResolvedAt = &res.Time
	}
	return &r, nil
}

// audit writes one audit row through q (a transaction, so it commits or rolls back with the decision it records).
func (s *Store) audit(ctx context.Context, q querier, actor, action, kind, target, ns, reportID, note string) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO moderation_audit (actor, action, target_kind, target_id, namespace, report_id, note)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,'')::uuid,$7)`, actor, action, kind, target, ns, reportID, clipRunes(note, moderationNoteMax))
	return err
}

// testHookReportCounted is nil outside tests.
var testHookReportCounted func()

// lockKey takes a transaction-scoped advisory lock: concurrent transactions asking for the same key run one after the other.
func lockKey(ctx context.Context, tx *sql.Tx, key string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}

// ---- reports ------------------------------------------------------------------------

// CreateReport records a report after the rate limit. A second open report of the same target by the same reporter is
// the same report (Duplicate=true, nothing new is stored).
func (s *Store) CreateReport(ctx context.Context, reporter, kind, target, ns, reason, details string) (*Report, error) {
	if reporter == "" || !reportReasons[reason] || (kind != "brain" && kind != "note") || target == "" || ns == "" {
		return nil, ErrInvalidInput
	}
	if reason == "other" && strings.TrimSpace(details) == "" {
		return nil, ErrInvalidInput
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	// Count, insert and audit run in ONE transaction behind a per-reporter lock, so parallel submissions cannot all
	// pass the hourly/daily caps.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockKey(ctx, tx, "modreport:"+reporter); err != nil {
		return nil, err
	}
	var hour, day int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE created_at > now() - interval '1 hour'), count(*)
		FROM content_reports WHERE reporter_user_id=$1 AND created_at > now() - interval '1 day'`, reporter).Scan(&hour, &day); err != nil {
		return nil, err
	}
	if hour >= reportsPerHour || day >= reportsPerDay {
		return nil, ErrReportLimit
	}
	if testHookReportCounted != nil {
		testHookReportCounted() // tests widen the count→insert window here to prove the lock closes it
	}
	details = clipRunes(strings.TrimSpace(details), reportDetailsMax)
	row := tx.QueryRowContext(ctx, `
		INSERT INTO content_reports (target_kind, target_id, namespace, reporter_user_id, reason, details)
		VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (reporter_user_id, target_kind, target_id) WHERE status = 'open' DO NOTHING
		RETURNING `+reportCols, kind, target, ns, reporter, reason, details)
	r, err := scanReport(row)
	if errors.Is(err, sql.ErrNoRows) {
		ex, err2 := scanReport(tx.QueryRowContext(ctx, `SELECT `+reportCols+` FROM content_reports
			WHERE reporter_user_id=$1 AND target_kind=$2 AND target_id=$3 AND status='open'`, reporter, kind, target))
		if err2 != nil {
			return nil, err2
		}
		ex.Duplicate = true
		return ex, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.audit(ctx, tx, reporter, "report", kind, target, ns, r.ID, reason); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return r, nil
}

// ListReports lists the queue (status "" = open; "all" = everything), oldest open first.
func (s *Store) ListReports(ctx context.Context, status string, limit int) ([]Report, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > moderationQueueMax {
		limit = 50
	}
	q := `SELECT ` + reportCols + ` FROM content_reports`
	var args []any
	order := ` ORDER BY created_at ASC`
	switch status {
	case "", "open":
		q += ` WHERE status='open'`
	case "all":
		order = ` ORDER BY created_at DESC`
	case "disabled", "removed", "dismissed":
		q += ` WHERE status=$1`
		args = append(args, status)
		order = ` ORDER BY resolved_at DESC NULLS LAST`
	default:
		return nil, ErrInvalidInput
	}
	rows, err := db.QueryContext(ctx, q+order+` LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Report{}
	for rows.Next() {
		r, err := scanReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// GetReport loads one report.
func (s *Store) GetReport(ctx context.Context, id string) (*Report, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	r, err := scanReport(db.QueryRowContext(ctx, `SELECT `+reportCols+` FROM content_reports WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// targetPreview fills what a moderator sees about the target.
func (s *Store) targetPreview(ctx context.Context, r *Report) {
	t := &ReportTarget{}
	db, err := s.db(ctx)
	if err != nil {
		return
	}
	switch r.TargetKind {
	case "note":
		if n, err := s.GetNote(ctx, r.TargetID); err == nil {
			t.Exists, t.Title, t.Body, t.Owner, t.Status = true, n.Title, clipRunes(n.Body, 4000), n.OwnerUserID, n.ModerationStatus
			t.Link = "/b/" + url.PathEscape(n.Namespace) + "/notes?id=" + n.ID
		}
	case "brain":
		t.Status = s.brainModeration(ctx, r.TargetID)
		var notes, mem int
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM notes WHERE namespace=$1 AND deleted_at IS NULL`, r.TargetID).Scan(&notes)
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM brain_members WHERE namespace=$1`, r.TargetID).Scan(&mem)
		t.Exists = notes > 0 || mem > 0
		t.NoteCount = notes
		t.Title = r.TargetID
		if prof, err := s.Profile(ctx, r.TargetID); err == nil && strings.TrimSpace(prof.DisplayName) != "" {
			t.Title = prof.DisplayName
		}
		_ = db.QueryRowContext(ctx, `SELECT user_id FROM brain_members WHERE namespace=$1 AND role='owner' ORDER BY created_at LIMIT 1`, r.TargetID).Scan(&t.Owner)
		t.Link = "/b/" + url.PathEscape(r.TargetID)
	}
	r.Target = t
}

// moderateNoteTx hides a note inside tx (status disabled|removed): the graph node is tombstoned like a delete and the
// chunk bookkeeping is cleared. The caller commits, then calls afterNoteModerated.
func (s *Store) moderateNoteTx(ctx context.Context, tx *sql.Tx, id, status, by string) (*Note, error) {
	if status != ModDisabled && status != ModRemoved {
		return nil, ErrInvalidInput
	}
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	cur, err := scanNote(tx.QueryRowContext(ctx, `SELECT `+noteCols+` FROM notes WHERE id=$1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	graph := *cur
	graph.Deleted = true // the graph treats it like a delete: node tombstoned, derived edges closed
	if err := syncNoteGraph(ctx, tx, &graph); err != nil {
		return nil, err
	}
	return scanNote(tx.QueryRowContext(ctx, `
		UPDATE notes SET moderation_status=$2, moderated_at=now(), moderated_by=$3, chunk_hashes='{}', indexed_version=0,
		       updated_at=clock_timestamp()
		WHERE id=$1 RETURNING `+noteCols, id, status, by))
}

// afterNoteModerated retires the note's chunk memories (recall, search) once the decision is committed.
func (s *Store) afterNoteModerated(ctx context.Context, n *Note) {
	s.invalidateNoteMemories(ctx, n.Namespace, n.ID, 0, "moderation")
	s.bumpEpoch(n.Namespace)
}

// ModerateNote hides a note on its own (a moderator action outside a report). The note row keeps its content for its
// owner and the moderators.
func (s *Store) ModerateNote(ctx context.Context, id, status, by string) (*Note, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	n, err := s.moderateNoteTx(ctx, tx, id, status, by)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.afterNoteModerated(ctx, n)
	return n, nil
}

// restoreNoteTx undoes a disable/remove inside tx. The caller commits, then calls afterNoteRestored.
func (s *Store) restoreNoteTx(ctx context.Context, tx *sql.Tx, id string) (*Note, error) {
	if !uuidRE.MatchString(id) {
		return nil, ErrNotFound
	}
	n, err := scanNote(tx.QueryRowContext(ctx, `
		UPDATE notes SET moderation_status=NULL, moderated_at=NULL, moderated_by=NULL, updated_at=clock_timestamp()
		WHERE id=$1 AND moderation_status IS NOT NULL RETURNING `+noteCols, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := syncNoteGraph(ctx, tx, n); err != nil {
		return nil, err
	}
	return n, nil
}

// afterNoteRestored re-indexes a restored note once the decision is committed.
func (s *Store) afterNoteRestored(ctx context.Context, n *Note, by string) {
	if !n.Deleted {
		n.chunkHashes = nil
		s.indexNote(ctx, n, NoteAuthor{UserID: by, Source: "api"})
	}
	s.bumpEpoch(n.Namespace)
}

// RestoreNoteModeration undoes a disable/remove: the note is visible again and is re-indexed.
func (s *Store) RestoreNoteModeration(ctx context.Context, id, by string) (*Note, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	n, err := s.restoreNoteTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	s.afterNoteRestored(ctx, n, by)
	return n, nil
}

// setBrainModerationTx disables/removes a brain inside tx; status "" restores it.
func (s *Store) setBrainModerationTx(ctx context.Context, q querier, ns, status, reason, by string) error {
	if status == "" {
		_, err := q.ExecContext(ctx, `DELETE FROM brain_moderation WHERE namespace=$1`, ns)
		return err
	}
	if status != ModDisabled && status != ModRemoved {
		return ErrInvalidInput
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO brain_moderation (namespace, status, reason, moderated_by) VALUES ($1,$2,$3,$4)
		ON CONFLICT (namespace) DO UPDATE SET status=EXCLUDED.status, reason=EXCLUDED.reason, moderated_by=EXCLUDED.moderated_by, moderated_at=now()`,
		ns, status, clipRunes(reason, moderationNoteMax), by)
	return err
}

// SetBrainModeration disables/removes a brain; status "" restores it.
func (s *Store) SetBrainModeration(ctx context.Context, ns, status, reason, by string) error {
	db, err := s.db(ctx)
	if err != nil {
		return err
	}
	err = s.setBrainModerationTx(ctx, db, ns, status, reason, by)
	s.bumpEpoch(ns)
	return err
}

// brainOwnersTx lists the owners of a brain (who get the notice) through q.
func brainOwnersTx(ctx context.Context, q querier, ns string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT user_id FROM brain_members WHERE namespace=$1 AND role='owner'`, ns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ResolveReport applies action (disable|remove|dismiss) to the report's target and closes every open report of the same
// target with that outcome. It returns the resolved report and the user ids to notify (the content's owners).
//
// The target change, the closing of the reports and every audit row are ONE transaction behind a per-target lock: two
// moderators resolving the same target (or report) at once run one after the other and the second gets ErrConflict; an
// audit failure undoes the decision instead of leaving content hidden with no record.
func (s *Store) ResolveReport(ctx context.Context, id, action, actor, note string) (*Report, []string, error) {
	var status string
	switch action {
	case "disable":
		status = ModDisabled
	case "remove":
		status = ModRemoved
	case "dismiss":
		status = "dismissed"
	default:
		return nil, nil, ErrInvalidInput
	}
	rep, err := s.GetReport(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	db, err := s.db(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if err := lockKey(ctx, tx, "modtarget:"+rep.TargetKind+":"+rep.TargetID); err != nil {
		return nil, nil, err
	}
	// Re-read under the lock: the report may have been closed while this call waited.
	cur, err := scanReport(tx.QueryRowContext(ctx, `SELECT `+reportCols+` FROM content_reports WHERE id=$1::uuid FOR UPDATE`, rep.ID))
	if err != nil {
		return nil, nil, err
	}
	if cur.Status != "open" {
		return cur, nil, ErrConflict
	}
	var owners []string
	var moderated *Note
	if status != "dismissed" {
		switch rep.TargetKind {
		case "note":
			n, err := s.moderateNoteTx(ctx, tx, rep.TargetID, status, actor)
			if err != nil {
				return nil, nil, err
			}
			moderated = n
			if n.OwnerUserID != "" {
				owners = append(owners, n.OwnerUserID)
			}
		case "brain":
			if err := s.setBrainModerationTx(ctx, tx, rep.TargetID, status, note, actor); err != nil {
				return nil, nil, err
			}
			if owners, err = brainOwnersTx(ctx, tx, rep.TargetID); err != nil {
				return nil, nil, err
			}
		}
	}
	note = clipRunes(strings.TrimSpace(note), moderationNoteMax)
	rows, err := tx.QueryContext(ctx, `
		UPDATE content_reports SET status=$4, resolved_at=now(), resolved_by=$5, resolution_note=$6
		WHERE target_kind=$1 AND target_id=$2 AND status='open' AND ($3::uuid = id OR $4 <> 'dismissed')
		RETURNING id::text`, rep.TargetKind, rep.TargetID, rep.ID, status, actor, note)
	if err != nil {
		return nil, nil, err
	}
	var closed []string
	for rows.Next() {
		var rid string
		if err := rows.Scan(&rid); err != nil {
			rows.Close()
			return nil, nil, err
		}
		closed = append(closed, rid)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, err
	}
	rows.Close()
	for _, rid := range closed {
		if err := s.audit(ctx, tx, actor, action, rep.TargetKind, rep.TargetID, rep.Namespace, rid, note); err != nil {
			return nil, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	if moderated != nil {
		s.afterNoteModerated(ctx, moderated)
	}
	if rep.TargetKind == "brain" && status != "dismissed" {
		s.bumpEpoch(rep.TargetID)
	}
	out, _ := s.GetReport(ctx, rep.ID)
	return out, owners, nil
}

// RestoreTarget lifts a disable/remove on a brain or a note (the outcome of an appeal). The restore and its audit row are
// one transaction behind the same per-target lock as ResolveReport.
func (s *Store) RestoreTarget(ctx context.Context, kind, target, actor, note string) (string, []string, error) {
	if kind != "note" && kind != "brain" {
		return "", nil, ErrInvalidInput
	}
	db, err := s.db(ctx)
	if err != nil {
		return "", nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	if err := lockKey(ctx, tx, "modtarget:"+kind+":"+target); err != nil {
		return "", nil, err
	}
	var ns string
	var owners []string
	var restored *Note
	switch kind {
	case "note":
		n, err := s.restoreNoteTx(ctx, tx, target)
		if err != nil {
			return "", nil, err
		}
		restored, ns = n, n.Namespace
		if n.OwnerUserID != "" {
			owners = append(owners, n.OwnerUserID)
		}
	case "brain":
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM brain_moderation WHERE namespace=$1 FOR UPDATE`, target).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, ErrNotFound
		}
		if err != nil {
			return "", nil, err
		}
		if err := s.setBrainModerationTx(ctx, tx, target, "", "", actor); err != nil {
			return "", nil, err
		}
		ns = target
		if owners, err = brainOwnersTx(ctx, tx, target); err != nil {
			return "", nil, err
		}
	}
	if err := s.audit(ctx, tx, actor, "restore", kind, target, ns, "", note); err != nil {
		return "", nil, err
	}
	if err := tx.Commit(); err != nil {
		return "", nil, err
	}
	if restored != nil {
		s.afterNoteRestored(ctx, restored, actor)
	} else {
		s.bumpEpoch(ns)
	}
	return ns, owners, nil
}

// ModerationAudit lists the audit log, newest first (optionally for one target).
func (s *Store) ModerationAudit(ctx context.Context, kind, target string, limit int) ([]AuditRow, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > moderationAuditKeep {
		limit = 100
	}
	q := `SELECT id, at, actor, action, target_kind, target_id, namespace, COALESCE(report_id::text,''), note FROM moderation_audit`
	var args []any
	if kind != "" && target != "" {
		q += ` WHERE target_kind=$1 AND target_id=$2`
		args = append(args, kind, target)
	}
	rows, err := db.QueryContext(ctx, q+` ORDER BY at DESC, id DESC LIMIT `+strconv.Itoa(limit), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var a AuditRow
		if err := rows.Scan(&a.ID, &a.At, &a.Actor, &a.Action, &a.TargetKind, &a.TargetID, &a.Namespace, &a.ReportID, &a.Note); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// MyModerated lists the content of a user that is currently disabled/removed (what the owner's notice points to).
func (s *Store) MyModerated(ctx context.Context, userID string) (map[string]any, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	notes := []map[string]any{}
	rows, err := db.QueryContext(ctx, `SELECT id::text, namespace, title, moderation_status, moderated_at FROM notes
		WHERE owner_user_id=$1 AND moderation_status IS NOT NULL ORDER BY moderated_at DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, ns, title, st string
		var at time.Time
		if rows.Scan(&id, &ns, &title, &st, &at) == nil {
			notes = append(notes, map[string]any{"id": id, "namespace": ns, "title": title, "status": st, "at": at})
		}
	}
	rows.Close()
	brains := []map[string]any{}
	rows, err = db.QueryContext(ctx, `SELECT b.namespace, b.status, b.moderated_at FROM brain_moderation b
		JOIN brain_members m ON m.namespace=b.namespace AND m.user_id=$1 AND m.role='owner' ORDER BY b.moderated_at DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ns, st string
		var at time.Time
		if rows.Scan(&ns, &st, &at) == nil {
			brains = append(brains, map[string]any{"namespace": ns, "status": st, "at": at})
		}
	}
	rows.Close()
	return map[string]any{"notes": notes, "brains": brains, "appealEmail": appealEmail()}, nil
}

// ---- HTTP ---------------------------------------------------------------------------

func (s *Service) mountModeration(r chi.Router, sec func(http.HandlerFunc) http.HandlerFunc) {
	r.Post("/api/reports", sec(s.ReportContent))
	r.Get("/api/me/moderation", sec(s.MyModeration))
	r.Get("/api/moderation/reports", sec(s.ListReportsHandler))
	r.Get("/api/moderation/reports/{id}", sec(s.GetReportHandler))
	r.Post("/api/moderation/reports/{id}/resolve", sec(s.ResolveReportHandler))
	r.Post("/api/moderation/restore", sec(s.RestoreHandler))
	r.Get("/api/moderation/audit", sec(s.ModerationAuditHandler))
}

// moderatorGuard: the queue is for moderators and admins only.
func (s *Service) moderatorGuard(w http.ResponseWriter, r *http.Request) (caller, bool) {
	c := s.identify(r)
	if !c.valid || !(c.admin || isModeratorRole(c.roles)) {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "moderators and admins only"))
		return c, false
	}
	return c, true
}

func actorOf(c caller) string {
	if c.userID != "" {
		return c.userID
	}
	return c.agent
}

// ReportContent — POST /api/reports {targetKind: brain|note, targetId, reason, details}
func (s *Service) ReportContent(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	c := s.identify(r)
	if !c.session || c.userID == "" {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "sign in to report content"))
		return
	}
	var in struct {
		TargetKind string `json:"targetKind"`
		TargetID   string `json:"targetId"`
		Reason     string `json:"reason"`
		Details    string `json:"details"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	in.TargetKind, in.TargetID = strings.TrimSpace(in.TargetKind), strings.TrimSpace(in.TargetID)
	var ns string
	switch in.TargetKind {
	case "note":
		n, err := s.Store.GetNote(r.Context(), in.TargetID)
		// You may only report what you can see: a hidden or unreadable note answers like a missing one.
		if err != nil || n.Deleted || !noteSeenBy(n, c.userID, c.admin || isModeratorRole(c.roles)) || !s.canRead(r, n.Namespace) {
			writeJSON(w, http.StatusNotFound, apiErr("not_found", "note not found"))
			return
		}
		if n.OwnerUserID == c.userID {
			writeJSON(w, http.StatusForbidden, apiErr("own_content", ErrOwnContent.Error()))
			return
		}
		ns = n.Namespace
	case "brain":
		if !s.canRead(r, in.TargetID) {
			writeJSON(w, http.StatusNotFound, apiErr("not_found", "brain not found"))
			return
		}
		if role, _ := s.Store.MemberRole(r.Context(), in.TargetID, c.userID); role == "owner" {
			writeJSON(w, http.StatusForbidden, apiErr("own_content", ErrOwnContent.Error()))
			return
		}
		ns = in.TargetID
	default:
		writeJSON(w, http.StatusBadRequest, apiErr("invalid_argument", "targetKind is brain or note"))
		return
	}
	rep, err := s.Store.CreateReport(r.Context(), c.userID, in.TargetKind, in.TargetID, ns, in.Reason, in.Details)
	switch {
	case errors.Is(err, ErrReportLimit):
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, http.StatusTooManyRequests, apiErr("rate_limited", err.Error()))
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	code := http.StatusCreated
	if rep.Duplicate {
		code = http.StatusOK
	}
	// The reporter's own report does not echo other people's data; the id is enough for a confirmation.
	writeJSON(w, code, map[string]any{"id": rep.ID, "status": rep.Status, "duplicate": rep.Duplicate, "createdAt": rep.CreatedAt})
}

// ListReportsHandler — GET /api/moderation/reports?status=open|all|disabled|removed|dismissed&limit=
func (s *Service) ListReportsHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.moderatorGuard(w, r); !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	reps, err := s.Store.ListReports(r.Context(), r.URL.Query().Get("status"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	for i := range reps {
		s.Store.targetPreview(r.Context(), &reps[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": reps})
}

// GetReportHandler — GET /api/moderation/reports/{id}: the report, its target and the target's audit trail.
func (s *Service) GetReportHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.moderatorGuard(w, r); !ok {
		return
	}
	rep, err := s.Store.GetReport(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	s.Store.targetPreview(r.Context(), rep)
	trail, _ := s.Store.ModerationAudit(r.Context(), rep.TargetKind, rep.TargetID, 50)
	writeJSON(w, http.StatusOK, map[string]any{"report": rep, "audit": trail})
}

// ResolveReportHandler — POST /api/moderation/reports/{id}/resolve {action: disable|remove|dismiss, note}
func (s *Service) ResolveReportHandler(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	c, ok := s.moderatorGuard(w, r)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
		Note   string `json:"note"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	rep, owners, err := s.Store.ResolveReport(r.Context(), chi.URLParam(r, "id"), in.Action, actorOf(c), in.Note)
	if err != nil {
		if errors.Is(err, ErrConflict) {
			writeJSON(w, http.StatusConflict, apiErr("conflict", "this report was already resolved"))
			return
		}
		writeErr(w, err)
		return
	}
	if in.Action == "disable" || in.Action == "remove" {
		s.notifyModeration(r.Context(), owners, rep, in.Action)
	}
	s.Store.targetPreview(r.Context(), rep)
	writeJSON(w, http.StatusOK, map[string]any{"report": rep})
}

// RestoreHandler — POST /api/moderation/restore {targetKind, targetId, note}: lift a disable/remove (an upheld appeal).
func (s *Service) RestoreHandler(w http.ResponseWriter, r *http.Request) {
	if !s.noteWriteGuard(w, r) {
		return
	}
	c, ok := s.moderatorGuard(w, r)
	if !ok {
		return
	}
	var in struct {
		TargetKind string `json:"targetKind"`
		TargetID   string `json:"targetId"`
		Note       string `json:"note"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	ns, owners, err := s.Store.RestoreTarget(r.Context(), in.TargetKind, in.TargetID, actorOf(c), in.Note)
	if err != nil {
		writeErr(w, err)
		return
	}
	s.notifyModeration(r.Context(), owners, &Report{TargetKind: in.TargetKind, TargetID: in.TargetID, Namespace: ns}, "restore")
	writeJSON(w, http.StatusOK, map[string]any{"restored": true, "namespace": ns})
}

// ModerationAuditHandler — GET /api/moderation/audit?kind=&target=&limit=
func (s *Service) ModerationAuditHandler(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.moderatorGuard(w, r); !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := s.Store.ModerationAudit(r.Context(), r.URL.Query().Get("kind"), r.URL.Query().Get("target"), limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": rows})
}

// MyModeration — GET /api/me/moderation: the caller's own content that is currently disabled or removed.
func (s *Service) MyModeration(w http.ResponseWriter, r *http.Request) {
	c := s.identify(r)
	if !c.session || c.userID == "" {
		writeJSON(w, http.StatusForbidden, apiErr("permission_denied", "sign in"))
		return
	}
	out, err := s.Store.MyModerated(r.Context(), c.userID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// notifyModeration tells the owners what happened and how to appeal (in-app notification + push, EN and AR).
func (s *Service) notifyModeration(ctx context.Context, owners []string, rep *Report, action string) {
	if rep == nil || len(owners) == 0 {
		return
	}
	what := "note"
	whatAr := "ملاحظة"
	name := rep.TargetID
	route := "/account/moderation"
	if rep.TargetKind == "brain" {
		what, whatAr = "brain", "دماغ"
		name = s.brainDisplayName(ctx, rep.TargetID)
	} else if n, err := s.Store.GetNote(ctx, rep.TargetID); err == nil {
		name = n.Title
	}
	mail := appealEmail()
	var en, ar pushText
	switch action {
	case "restore":
		en = pushText{Title: "Your " + what + " is visible again", Body: "A moderator restored \"" + name + "\". Thank you for your patience."}
		ar = pushText{Title: "عادت " + whatAr + " إلى الظهور", Body: "أعاد أحد المشرفين «" + name + "». شكرًا لصبرك."}
	case "remove":
		en = pushText{Title: "Your " + what + " was removed", Body: "\"" + name + "\" was removed because it breaks the Zekra content policy. If you think this is a mistake, appeal by email to " + mail + "."}
		ar = pushText{Title: "تمت إزالة " + whatAr + " الخاصة بك", Body: "أُزيل «" + name + "» لمخالفته سياسة المحتوى في ذكرى. إن كنت ترى أن هذا خطأ فاستأنف القرار بالبريد إلى " + mail + "."}
	default:
		en = pushText{Title: "Your " + what + " was disabled", Body: "\"" + name + "\" is hidden from other people after a report. You can still open it. To appeal, email " + mail + "."}
		ar = pushText{Title: "تم تعطيل " + whatAr + " الخاصة بك", Body: "«" + name + "» مخفي عن الآخرين بعد بلاغ. ما زال بإمكانك فتحه. للاستئناف راسل " + mail + "."}
	}
	msg := pushMessage{
		Text: map[string]pushText{"en": en, "ar": ar},
		Data: map[string]string{"type": "moderation", "route": route, "namespace": rep.Namespace, "action": action},
	}
	for _, u := range owners {
		_, _ = s.notify(ctx, u, msg)
	}
}
