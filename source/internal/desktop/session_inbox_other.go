//go:build !linux

package desktop

import "context"

func (a *App) startSessionInbox(context.Context) {}
