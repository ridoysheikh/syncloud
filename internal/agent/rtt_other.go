//go:build !linux

package agent

import "errors"

func socketRTTs(uint16) ([]rttConn, error) { return nil, errors.New("only on Linux") }
