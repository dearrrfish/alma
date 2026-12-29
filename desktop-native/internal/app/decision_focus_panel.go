//go:build !js && !linux && !windows

package app

import "github.com/egoist/mygo"

// MyGo creates Quick Chat as a nonactivating NSPanel on macOS. Ordering
// it out releases key status back to the previous responder, including an
// external full-screen app. An explicit Focus would activate Alma and can
// switch Spaces. Leave this to the OS on other unsupported backends too.
func (*decisionFocus) captureNative(_, _ *mygo.Window) {}
