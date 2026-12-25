//go:build !unix && !windows

package inputbox

import "errors"

func nativeTakeRaw() (func(), error) {
	return nil, errors.New("raw terminal input is not supported on this platform")
}

func nativeResizeWatcher() func() { return func() {} }
