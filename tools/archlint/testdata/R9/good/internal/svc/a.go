// Parity: n/a (archlint fixture)
package svc

import "context"

type P struct{}

func (P) Acquire(ctx context.Context) (*int, error) { return nil, nil }

func f(p P) error {
	lease, err := p.Acquire(context.Background())
	if err != nil {
		return err
	}
	_ = *lease
	return nil
}
