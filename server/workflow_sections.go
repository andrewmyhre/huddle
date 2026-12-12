package server

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Workflow sections (IMM-3258): named, coloured bands across the editor's
// canvas, each covering a contiguous run of the workflow's top-level steps
// ("gather data", then "consolidate"). They are annotation only: the engine,
// routing and the run snapshot never read them.
//
// A section is stored as the top-level step it starts at, plus a name and a
// colour. It runs until the next section's first step in the top-level step
// order, so the steps' order is the sections' order. The steps above the first
// stored section are the implicit default section, which has no row and no
// name: a workflow with no rows is one unnamed section. Renaming the default
// stores a section whose first step is the workflow's first top-level step.
//
// The sections are read and written with the workflow: GET and PATCH
// /orgs/{orgID}/workflows/{workflowID} carry `sections`, and a PATCH that
// sends it replaces the whole list under the workflow's row lock (IMM-3253),
// so it needs the workflow PATCH's permission (Workflows: Patch).
//
// When a section's first step is deleted, or moved into a for-each's body,
// the step store moves the section to the next top-level step by position in
// the same transaction, under the same lock, before the step write. It drops
// the section when no top-level step follows or the next one already starts a
// section (sectionMoves). The rule is Go, not a trigger, so the in-memory
// stores of the tests hold it too.

const (
	maxSectionName = 60
	// maxWorkflowSections bounds the sections of one workflow.
	maxWorkflowSections = 50
)

// sectionColors are the colours a section may take: the UI's tone palette,
// the --tone-* tokens of ui/src/app.css, by name. The migration's CHECK holds
// the same list.
var sectionColors = []string{"gray", "blue", "green", "amber", "red", "orange", "purple", "teal", "pink"}

// sectionIn is one section of a replace, cleaned. ID is minted for a new one.
type sectionIn struct {
	ID        pgtype.UUID
	New       bool
	Name      string
	Color     string
	FirstStep pgtype.UUID
}

// WorkflowSection is a section as the API shows it.
type WorkflowSection struct {
	ID          string `json:"id" format:"uuid"`
	Name        string `json:"name" doc:"The section's name: 1 to 60 characters, no leading or trailing space."`
	Color       string `json:"color" doc:"A colour of the UI's tone palette: gray, blue, green, amber, red, orange, purple, teal or pink."`
	FirstStepID string `json:"first_step_id" format:"uuid" doc:"The top-level step the section starts at. It runs until the next section's first step."`
}

// WorkflowSectionIn is one section of a PATCH's whole new list.
type WorkflowSectionIn struct {
	ID          string `json:"id,omitempty" required:"false" format:"uuid" doc:"A section the workflow has, to keep (rename, recolour or move it). Omit for a new section."`
	Name        string `json:"name" doc:"1 to 60 characters once trimmed, no NUL character."`
	Color       string `json:"color" doc:"One of gray, blue, green, amber, red, orange, purple, teal or pink."`
	FirstStepID string `json:"first_step_id" format:"uuid" doc:"A top-level step of this workflow (not in a for-each's body). Each section starts at a different step."`
}

func sectionsOut(rows []sqlc.WorkflowSection) []WorkflowSection {
	out := make([]WorkflowSection, 0, len(rows))
	for _, s := range rows {
		out = append(out, WorkflowSection{ID: uuidString(s.ID), Name: s.Name, Color: s.Color, FirstStepID: uuidString(s.FirstStepID)})
	}
	return out
}

func cleanSectionName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch n := utf8.RuneCountInString(name); {
	case n == 0:
		return "", huma.Error422UnprocessableEntity("a section's name must not be blank")
	case n > maxSectionName:
		return "", huma.Error422UnprocessableEntity("a section's name must be at most 60 characters")
	case hasNULChar(name):
		return "", huma.Error422UnprocessableEntity("a section's name must not contain a NUL character")
	}
	return name, nil
}

func cleanSectionColor(c string) (string, error) {
	for _, ok := range sectionColors {
		if c == ok {
			return c, nil
		}
	}
	return "", huma.Error422UnprocessableEntity("a section's colour must be one of " + strings.Join(sectionColors, ", "))
}

// cleanSections checks a PATCH's list on its own (names, colours, ids, the
// limit, one section per step) and mints the new sections' ids. Whether each
// first step is a top-level step of the workflow, and each kept id one of its
// sections, is checkSections's, under the lock.
func cleanSections(raw []WorkflowSectionIn) ([]sectionIn, error) {
	if len(raw) > maxWorkflowSections {
		return nil, huma.Error422UnprocessableEntity(fmt.Sprintf("a workflow may have at most %d sections", maxWorkflowSections))
	}
	out := make([]sectionIn, 0, len(raw))
	ids, firsts := map[pgtype.UUID]bool{}, map[pgtype.UUID]bool{}
	for i, r := range raw {
		at := fmt.Sprintf("sections[%d]: ", i)
		var s sectionIn
		var err error
		if s.Name, err = cleanSectionName(r.Name); err != nil {
			return nil, huma.Error422UnprocessableEntity(at + err.Error())
		}
		if s.Color, err = cleanSectionColor(r.Color); err != nil {
			return nil, huma.Error422UnprocessableEntity(at + err.Error())
		}
		if s.FirstStep, err = parseUUID(r.FirstStepID); err != nil || !s.FirstStep.Valid {
			return nil, huma.Error422UnprocessableEntity(at + "first_step_id must be a step id")
		}
		if firsts[s.FirstStep] {
			return nil, huma.Error422UnprocessableEntity(at + "two sections start at the same step; each section starts at a different step")
		}
		firsts[s.FirstStep] = true
		if r.ID == "" {
			if s.ID, err = newUUID(); err != nil {
				return nil, err
			}
			s.New = true
		} else {
			if s.ID, err = parseUUID(r.ID); err != nil || !s.ID.Valid {
				return nil, huma.Error422UnprocessableEntity(at + "id must be a section id, or left out for a new section")
			}
			if ids[s.ID] {
				return nil, huma.Error422UnprocessableEntity(at + "the same section is listed twice")
			}
			ids[s.ID] = true
		}
		out = append(out, s)
	}
	return out, nil
}

// checkSections holds the rules that need the workflow as it is under its
// lock: each first step is a top-level step of steps, and each kept id is one
// of stored.
func checkSections(list []sectionIn, steps []stepRow, stored []sqlc.WorkflowSection) error {
	top := map[pgtype.UUID]bool{}
	body := map[pgtype.UUID]bool{}
	for _, s := range steps {
		if s.ParentStepID.Valid {
			body[s.ID] = true
		} else {
			top[s.ID] = true
		}
	}
	have := map[pgtype.UUID]bool{}
	for _, s := range stored {
		have[s.ID] = true
	}
	for i, s := range list {
		at := fmt.Sprintf("sections[%d]: ", i)
		switch {
		case body[s.FirstStep]:
			return huma.Error422UnprocessableEntity(at + "a section must start at a top-level step, not a step inside a for-each's body")
		case !top[s.FirstStep]:
			return huma.Error422UnprocessableEntity(at + "first_step_id is not a step of this workflow")
		case !s.New && !have[s.ID]:
			return huma.Error422UnprocessableEntity(at + "this workflow has no section with that id (it may have been removed); leave id out to add a new one")
		}
	}
	return nil
}

// topLevelOrder is the ids of the top-level steps of all, by position.
func topLevelOrder(all []stepRow) []pgtype.UUID {
	top := make([]stepRow, 0, len(all))
	for _, s := range all {
		if !s.ParentStepID.Valid {
			top = append(top, s)
		}
	}
	sort.SliceStable(top, func(i, j int) bool { return top[i].Position < top[j].Position })
	out := make([]pgtype.UUID, 0, len(top))
	for _, s := range top {
		out = append(out, s.ID)
	}
	return out
}

// sectionMoves is what a step write does to the sections (IMM-3258). all are
// the workflow's steps before the write, under its lock; leaving says whether
// a step stops being top level (deleted, or moved into a body). A section whose
// first step is leaving moves to the next top-level step after it, by position,
// that is not leaving and starts no section; if the next such step already
// starts one, or there is none, the section is dropped (its steps join the
// section above). moves maps a section id to its new first step.
func sectionMoves(sections []sqlc.WorkflowSection, all []stepRow, leaving func(pgtype.UUID) bool) (moves map[pgtype.UUID]pgtype.UUID, drops []pgtype.UUID) {
	order := topLevelOrder(all)
	at := make(map[pgtype.UUID]int, len(order))
	for i, id := range order {
		at[id] = i
	}
	starts := map[pgtype.UUID]bool{}
	for _, s := range sections {
		if !leaving(s.FirstStepID) {
			starts[s.FirstStepID] = true
		}
	}
	moves = map[pgtype.UUID]pgtype.UUID{}
	for _, s := range sections {
		if !leaving(s.FirstStepID) {
			continue
		}
		i, ok := at[s.FirstStepID]
		if !ok {
			drops = append(drops, s.ID)
			continue
		}
		next := pgtype.UUID{}
		for _, id := range order[i+1:] {
			if !leaving(id) {
				next = id
				break
			}
		}
		if !next.Valid || starts[next] {
			drops = append(drops, s.ID)
			continue
		}
		starts[next] = true
		moves[s.ID] = next
	}
	return moves, drops
}

// reanchorSections applies sectionMoves in the step write's transaction,
// before the step is deleted or moved (the caller holds the workflow's lock).
func reanchorSections(ctx context.Context, q *sqlc.Queries, org, workflow pgtype.UUID, all []stepRow, leaving func(pgtype.UUID) bool) error {
	sections, err := q.ListWorkflowSections(ctx, sqlc.ListWorkflowSectionsParams{WorkflowID: workflow, OrganizationID: org})
	if err != nil || len(sections) == 0 {
		return err
	}
	moves, drops := sectionMoves(sections, all, leaving)
	for _, id := range drops {
		if err := q.DeleteWorkflowSection(ctx, sqlc.DeleteWorkflowSectionParams{ID: id, WorkflowID: workflow}); err != nil {
			return err
		}
	}
	for id, to := range moves {
		if err := q.MoveWorkflowSection(ctx, sqlc.MoveWorkflowSectionParams{ID: id, WorkflowID: workflow, FirstStepID: to}); err != nil {
			return err
		}
	}
	return nil
}

// writeSections makes the workflow's sections the list given (the caller holds
// the workflow's lock and has checked the list): kept ones are changed in one
// statement, the rest of the stored ones removed, and the new ones added.
func writeSections(ctx context.Context, q *sqlc.Queries, workflow pgtype.UUID, list []sectionIn) error {
	keep := []pgtype.UUID{}
	var names, colors []string
	var firsts []pgtype.UUID
	for _, s := range list {
		if !s.New {
			keep, names, colors, firsts = append(keep, s.ID), append(names, s.Name), append(colors, s.Color), append(firsts, s.FirstStep)
		}
	}
	if err := q.DeleteWorkflowSectionsExcept(ctx, sqlc.DeleteWorkflowSectionsExceptParams{WorkflowID: workflow, Keep: keep}); err != nil {
		return err
	}
	if len(keep) > 0 {
		if err := q.SetWorkflowSections(ctx, sqlc.SetWorkflowSectionsParams{WorkflowID: workflow, Ids: keep, Names: names, Colors: colors, FirstStepIds: firsts}); err != nil {
			return err
		}
	}
	for _, s := range list {
		if s.New {
			if err := q.InsertWorkflowSection(ctx, sqlc.InsertWorkflowSectionParams{ID: s.ID, WorkflowID: workflow, Name: s.Name, Color: s.Color, FirstStepID: s.FirstStep}); err != nil {
				return err
			}
		}
	}
	return nil
}

// sortSections puts sections in the order of their first steps among all, as
// ListWorkflowSections does.
func sortSections(sections []sqlc.WorkflowSection, all []stepRow) {
	pos := make(map[pgtype.UUID]int32, len(all))
	for _, s := range all {
		pos[s.ID] = s.Position
	}
	sort.SliceStable(sections, func(i, j int) bool { return pos[sections[i].FirstStepID] < pos[sections[j].FirstStepID] })
}
