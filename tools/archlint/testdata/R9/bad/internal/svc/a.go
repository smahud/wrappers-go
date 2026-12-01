// Parity: n/a (archlint fixture)
package svc

import "context"

type P struct{}

func (P) Acquire(ctx context.Context) (*int, error) { return nil, nil }

func f(p P) {
	p.Acquire(context.Background())           // want R9
	_, err := p.Acquire(context.Background()) // want R9
	_ = err
	lease, _ := p.Acquire(context.Background())
	_ = lease // want R9
}
