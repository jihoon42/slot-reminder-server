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

func (unimplemented) CreateEvent(context.Context, apigen.CreateEventRequestObject) (apigen.CreateEventResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) CreateFeed(context.Context, apigen.CreateFeedRequestObject) (apigen.CreateFeedResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) CreateTimetable(context.Context, apigen.CreateTimetableRequestObject) (apigen.CreateTimetableResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) CreateTimetableItem(context.Context, apigen.CreateTimetableItemRequestObject) (apigen.CreateTimetableItemResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) DeleteEvent(context.Context, apigen.DeleteEventRequestObject) (apigen.DeleteEventResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) DeleteTimetable(context.Context, apigen.DeleteTimetableRequestObject) (apigen.DeleteTimetableResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) DeleteTimetableItem(context.Context, apigen.DeleteTimetableItemRequestObject) (apigen.DeleteTimetableItemResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetAgenda(context.Context, apigen.GetAgendaRequestObject) (apigen.GetAgendaResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetFeedCalendar(context.Context, apigen.GetFeedCalendarRequestObject) (apigen.GetFeedCalendarResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetNotificationSettings(context.Context, apigen.GetNotificationSettingsRequestObject) (apigen.GetNotificationSettingsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetSyncStatus(context.Context, apigen.GetSyncStatusRequestObject) (apigen.GetSyncStatusResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) GetTimetable(context.Context, apigen.GetTimetableRequestObject) (apigen.GetTimetableResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListEvaluations(context.Context, apigen.ListEvaluationsRequestObject) (apigen.ListEvaluationsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListEvents(context.Context, apigen.ListEventsRequestObject) (apigen.ListEventsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListFeeds(context.Context, apigen.ListFeedsRequestObject) (apigen.ListFeedsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListNotifications(context.Context, apigen.ListNotificationsRequestObject) (apigen.ListNotificationsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListSlotWindows(context.Context, apigen.ListSlotWindowsRequestObject) (apigen.ListSlotWindowsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ListTimetables(context.Context, apigen.ListTimetablesRequestObject) (apigen.ListTimetablesResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) RegisterDevice(context.Context, apigen.RegisterDeviceRequestObject) (apigen.RegisterDeviceResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) ReplaceTimetableItem(context.Context, apigen.ReplaceTimetableItemRequestObject) (apigen.ReplaceTimetableItemResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) RequestSync(context.Context, apigen.RequestSyncRequestObject) (apigen.RequestSyncResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) RevokeFeed(context.Context, apigen.RevokeFeedRequestObject) (apigen.RevokeFeedResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) UnregisterDevice(context.Context, apigen.UnregisterDeviceRequestObject) (apigen.UnregisterDeviceResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) UpdateEvent(context.Context, apigen.UpdateEventRequestObject) (apigen.UpdateEventResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) UpdateNotificationSettings(context.Context, apigen.UpdateNotificationSettingsRequestObject) (apigen.UpdateNotificationSettingsResponseObject, error) {
	return nil, errNotImplemented
}

func (unimplemented) UpdateTimetable(context.Context, apigen.UpdateTimetableRequestObject) (apigen.UpdateTimetableResponseObject, error) {
	return nil, errNotImplemented
}
