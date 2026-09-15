package api

import (
	"context"

	"github.com/jihoon42/slot-reminder-server/internal/apigen"
)

// unimplemented answers 501 for the operations that are not built yet, so
// handlers satisfies apigen.StrictServerInterface as the API grows one
// package at a time (architecture.md §13). Remove a method here when you
// implement it on handlers; the compiler then insists on the real one.
type unimplemented struct{}

func (unimplemented) CreateFeed(context.Context, apigen.CreateFeedRequestObject) (apigen.CreateFeedResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetFeedCalendar(context.Context, apigen.GetFeedCalendarRequestObject) (apigen.GetFeedCalendarResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListFeeds(context.Context, apigen.ListFeedsRequestObject) (apigen.ListFeedsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) RevokeFeed(context.Context, apigen.RevokeFeedRequestObject) (apigen.RevokeFeedResponseObject, error) {
	return nil, errNotImplemented
}
