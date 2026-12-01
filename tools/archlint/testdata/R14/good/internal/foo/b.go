// Parity: n/a (archlint fixture)
package foo

type resp struct{ Choices []int }

func enclosing(r resp) int {
	if len(r.Choices) > 0 {
		return r.Choices[0]
	}
	return 0
}

func enclosingNonZero(choices []int) int {
	if len(choices) != 0 && choices[0] > 1 {
		return choices[0]
	}
	return 0
}

func orShortCircuit(choices []int) bool {
	return len(choices) == 0 || choices[0] > 0
}

func earlyContinue(all [][]int) (n int) {
	for _, choices := range all {
		if len(choices) < 1 {
			continue
		}
		n += choices[0]
	}
	return n
}

func aliasGuarded(r resp) int {
	ch := r.Choices
	if len(ch) == 0 {
		return 0
	}
	return ch[0]
}

func aliasGuardOnOriginal(r resp) int {
	if len(r.Choices) == 0 {
		panic("empty")
	}
	ch := r.Choices
	return ch[0]
}

func elseOfEmpty(choices []int) int {
	if len(choices) == 0 {
		return 0
	} else {
		return choices[0]
	}
}

func rangeBody(choices []int) int {
	for range choices {
		return choices[0]
	}
	return 0
}

func tagless(choices []int) int {
	switch {
	case len(choices) >= 1:
		return choices[0]
	}
	return 0
}

func closure(choices []int) func() int {
	if len(choices) == 0 {
		return nil
	}
	return func() int { return choices[0] }
}

// not a choices slice: the indexed value is Content, whose parent path mentions choices
type delta struct{ Content []int }
type chunk struct{ Choices []struct{ Delta delta } }

func contentOnly(c chunk) int {
	if len(c.Choices) == 0 {
		return 0
	}
	return c.Choices[0].Delta.Content[0]
}

func notChoices(items []int) int { return items[0] }
