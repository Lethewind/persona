package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devices"
)

type devicesListReply struct {
	Devices     []Device    `json:"devices"`
	PhoneOnline bool        `json:"phone_online"`
	Apps        []ClientApp `json:"apps"`
}

func withCachedDevices(ctx context.Context) context.Context {
	return devicelist.WithCachedDevices(ctx)
}

type requestDeviceMemoKey struct{}

func requestDevicesMemo(ctx context.Context) *devicelist.Memo[devicesListReply] {
	memo, _ := ctx.Value(requestDeviceMemoKey{}).(*devicelist.Memo[devicesListReply])
	return memo
}

// withRequestDeviceMemo shares the first inventory read and memoizes settings for this request (#22794).
func withRequestDeviceMemo(ctx context.Context) context.Context {
	return context.WithValue(models.WithSettingsMemo(ctx), requestDeviceMemoKey{}, new(devicelist.Memo[devicesListReply]))
}

// withRequestDevices is ctx with a request's device memo that already holds devs: what reads the inventory under it
// asks the hub for no list.
func withRequestDevices(ctx context.Context, devs ...Device) context.Context {
	return context.WithValue(ctx, requestDeviceMemoKey{}, devicelist.SeededMemo(devicesListReply{Devices: devs}))
}

// withTaskViewMemo lets a task view share its reads across rows: the hub's inventory, the settings and the
// launchers' (#22219).
func withTaskViewMemo(ctx context.Context) context.Context {
	return models.WithLauncherViewMemo(withRequestDeviceMemo(withCachedDevices(ctx)))
}

// withoutRequestDeviceMemo keeps caller metadata for a launcher refresh but hides its read-only snapshots.
// context.WithoutCancel alone preserves context values.
func withoutRequestDeviceMemo(ctx context.Context) context.Context {
	if requestDevicesMemo(ctx) == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, requestDeviceMemoKey{}, nil)
	return context.WithValue(ctx, models.SettingsMemoKey{}, nil)
}

func (s *Service) invalidateDevicesList() {
	s.devicesList.Invalidate()
	s.todoListResponses.sessions.Invalidate("")
}

func (s *Service) fetchDevicesList(ctx context.Context) (devicesListReply, error) {
	var reply devicesListReply
	err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &reply)
	if err != nil {
		s.logf("assistant: devices: %v", err)
	}
	return reply, err
}

func (s *Service) deviceInventoryWithErr(ctx context.Context) (devicesListReply, error) {
	if memo := requestDevicesMemo(ctx); memo != nil {
		return memo.Read(ctx, s.devicesList, s.fetchDevicesList)
	}
	return s.devicesList.Read(ctx, s.fetchDevicesList)
}

func (s *Service) deviceInventory(ctx context.Context) devicesListReply {
	reply, _ := s.deviceInventoryWithErr(ctx)
	return reply
}

func (s *Service) deviceWithErr(ctx context.Context, id string) (Device, bool, error) {
	reply, err := s.deviceInventoryWithErr(ctx)
	return devicelist.Find(reply.Devices, id, err)
}

func (s *Service) resolveDeviceForTarget(ctx context.Context, id string) (Device, bool, error) {
	var local func(string) (devices.Summary, bool)
	if s.devs != nil {
		local = s.devs.Summary
	}
	return devicelist.Lookup(ctx, id, local, func(ctx context.Context) ([]Device, error) {
		reply, err := s.deviceInventoryWithErr(ctx)
		return reply.Devices, err
	})
}

// devicesAndPhone is the hub's machine inventory, phone connection, and app versions.
func (s *Service) devicesAndPhone(ctx context.Context) ([]Device, bool, []ClientApp) {
	reply := s.deviceInventory(ctx)
	return slices.Clone(reply.Devices), reply.PhoneOnline, slices.Clone(reply.Apps)
}
