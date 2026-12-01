// Parity: n/a (archlint fixture)
package proxy

type L struct{}

type S struct{}

func (S) Reveal() string { return "" }

func (L) Key() S { return S{} }

func f(l L) string {
	return l.Key().Reveal()
}
