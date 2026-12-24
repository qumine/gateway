package dataplane

import (
	"cmp"

	gatewayv1alpha1 "github.com/qumine/gateway/api/gateway/v1alpha1"

	"github.com/qumine/gateway/routing"
)

const defaultDisconnectMessage = "This server is not available right now. Please try again later."

func unavailableMOTD(u *gatewayv1alpha1.UnavailableResponse, wakeAllowed bool) string {
	if wakeAllowed && u.WakeOnJoin && u.SleepingMOTD != "" {
		return string(u.SleepingMOTD)
	}
	return string(u.MOTD)
}

func disconnectMessage(b *routing.Binding, wakeAllowed bool) string {
	if b == nil || b.Unavailable == nil {
		return defaultDisconnectMessage
	}
	if u := b.Unavailable; wakeAllowed && u.WakeOnJoin && u.StartupMessage != "" {
		return string(u.StartupMessage)
	}
	return cmp.Or(string(b.Unavailable.DisconnectMessage), defaultDisconnectMessage)
}
