// Parity: n/a (archlint fixture)
package svc

type L struct{}

func (L) Key() string { return "" }

func f(l L) {
	_ = string(l.Key())  // want R12
	_ = []byte(l.Key())  // want R12
	_ = l.Key().Reveal() // want R12
}
