package tfc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"stillsuit/internal/control"
)

// ListItem is one team of list. It holds no token and no token ID.
type ListItem struct {
	Team    string    `json:"team"`
	Expires time.Time `json:"expires"`
	Default bool      `json:"default"`
}

// Kind is the session side of the tfc kind. It implements control.Kind.
type Kind struct{ s *Session }

// Kind returns the control kind of the session.
func (s *Session) Kind() control.Kind { return &Kind{s} }

func (k *Kind) logf(format string, args ...any) {
	fmt.Fprintf(k.s.cfg.Log, "control: "+format+"\n", args...)
}

func (k *Kind) team(args json.RawMessage, op string) (Team, error) {
	var v string
	err := json.Unmarshal(args, &v)
	var t Team
	if err == nil {
		t, err = k.s.cfg.ParseTeam(v)
	}
	if err != nil {
		k.logf("fail %s tfc reason=bad-request", op)
		return Team{}, control.UsageError("%v", err)
	}
	return t, nil
}

// Add mints a token for the team. Every failure is reason tfc-api, also a
// team the session already has.
func (k *Kind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	t, err := k.team(args, control.OpAdd)
	if err != nil {
		return nil, err
	}
	exp, err := k.s.Add(ctx, t)
	if err != nil {
		k.logf("fail add tfc %s reason=tfc-api", t)
		return nil, control.FailedError("%v", err)
	}
	k.logf("add tfc %s expires=%s", t, exp.UTC().Format(time.RFC3339))
	return json.Marshal(ListItem{Team: t.String(), Expires: exp})
}

// Remove deletes the token of the team. A team the session lacks is a
// usage error.
func (k *Kind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	t, err := k.team(args, control.OpRemove)
	if err != nil {
		return nil, err
	}
	if err := k.s.Remove(ctx, t); err != nil {
		if errors.Is(err, errNotInSession) {
			k.logf("fail remove tfc %s reason=not-found", t)
			return nil, control.UsageError("%v", err)
		}
		k.logf("fail remove tfc %s reason=tfc-api", t)
		return nil, control.FailedError("%v", err)
	}
	k.logf("remove tfc %s", t)
	return json.Marshal(ListItem{Team: t.String()})
}

// List returns the teams as ListItem.
func (k *Kind) List() (json.RawMessage, error) { return json.Marshal(k.s.List()) }

// Count is not shown, ps has no TFC column.
func (k *Kind) Count() (int, bool) { return 0, false }
