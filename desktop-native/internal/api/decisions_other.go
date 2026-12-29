//go:build !linux && !darwin

package api

import "context"

func ReadDecisionDiscovery(string) (DecisionDiscovery, error) {
	return DecisionDiscovery{}, ErrDecisionUnavailable
}

func (*DecisionClient) Watch(context.Context, func(uint64)) error { return ErrDecisionUnavailable }
