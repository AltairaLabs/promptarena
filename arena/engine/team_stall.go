package engine

import (
	"errors"
	"strings"

	"github.com/AltairaLabs/PromptKit/runtime/v2/composition/team"
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"
)

// StopReasonTeamStalled marks a run whose team step ended because every member
// waited. The agents did that, so it is a verdict and the run is not
// inconclusive.
const StopReasonTeamStalled = "team_stalled"

// teamsMetaKey is the composition metadata with the record of each team, by step.
const teamsMetaKey = "composition_teams"

// teamStalledError reports a team that stalled by its own doing.
type teamStalledError struct{ err error }

func (e *teamStalledError) Error() string { return e.err.Error() }

func (e *teamStalledError) Unwrap() error { return e.err }

// blameTeam returns err as a teamStalledError when a team stalled by its own
// doing. A team that lost a member to anything else, such as a provider that was
// down, may have stalled for want of it, so that says nothing about the agents.
func blameTeam(req *ConversationRequest, err error) error {
	if !errors.Is(err, stage.ErrTeamStalled) {
		return err
	}
	if req.CompositionRecorder != nil {
		teams, _ := req.CompositionRecorder.CompositionMetadata()[teamsMetaKey].(map[string]stage.TeamRecord)
		for step := range teams {
			if record := teams[step]; stalledWithoutMember(&record) {
				return err
			}
		}
	}
	return &teamStalledError{err}
}

// stalledWithoutMember reports whether a team that stalled had lost a member to
// anything but the member's own round limit.
func stalledWithoutMember(record *stage.TeamRecord) bool {
	if record.End == nil || record.End.Kind != team.EndStalled {
		return false
	}
	for i := range record.Members {
		if m := &record.Members[i]; m.Ended == team.MemberLost && !usedUpRounds(m.Reason) {
			return true
		}
	}
	return false
}

// usedUpRounds reports whether a member was lost at its round limit. The record
// has only the text of the error.
func usedUpRounds(reason string) bool {
	text, _, _ := strings.Cut((&stage.MaxRoundsError{}).Error(), "(")
	return strings.Contains(reason, text)
}
