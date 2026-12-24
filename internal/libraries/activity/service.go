package activity

import (
	"context"
	"fmt"

	"github.com/tim-the-toolman-taylor/nivek/internal/libraries/nivek"
)

// NivekActivityService reads and saves a channel's activity switches. Callers
// take channelTwitchID from the authenticated session (dashboard) or the
// signed bot request, never from user input.
type NivekActivityService interface {
	// List returns every activity's state; unsaved ones are on.
	List(ctx context.Context, channelTwitchID string) (States, error)
	// Set saves one switch. ErrUnknown for a bad key, ErrUnavailable when the
	// activity's command doesn't exist in this database.
	Set(ctx context.Context, channelTwitchID string, key Key, enabled bool) error
}

type nivekActivityServiceImpl struct {
	store Store
}

func NewService(svc nivek.NivekService) NivekActivityService {
	return NewServiceWithStore(NewStore(svc.Postgres().GetDefaultConnection()))
}

// NewServiceWithStore builds the service on a given store (tests use a fake).
func NewServiceWithStore(store Store) NivekActivityService {
	return &nivekActivityServiceImpl{store: store}
}

func (s *nivekActivityServiceImpl) List(ctx context.Context, channelTwitchID string) (States, error) {
	states := defaultStates()
	overrides, err := s.store.CommandOverrides(ctx, channelTwitchID)
	if err != nil {
		return nil, err
	}
	for key, trigger := range commandTriggers {
		if enabled, ok := overrides[trigger]; ok {
			states[key] = enabled
		}
	}
	if states[AutoShout], err = s.store.AutoShoutEnabled(ctx, channelTwitchID); err != nil {
		return nil, err
	}
	return states, nil
}

func (s *nivekActivityServiceImpl) Set(ctx context.Context, channelTwitchID string, key Key, enabled bool) error {
	if key == AutoShout {
		return s.store.SetAutoShoutEnabled(ctx, channelTwitchID, enabled)
	}
	trigger, ok := Trigger(key)
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknown, key)
	}
	found, err := s.store.SetCommandEnabled(ctx, channelTwitchID, trigger, enabled)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: %s", ErrUnavailable, trigger)
	}
	return nil
}
