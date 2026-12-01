// Parity: n/a (archlint fixture)
package foo

type resp struct{ Choices []int }

// the len() test comes after the index
func lateGuard(choices []int) int {
	x := choices[0] // want R14
	_ = len(choices)
	return x
}

// an alias of a choices slice is still a choices slice
func aliased(r resp) int {
	ch := r.Choices
	return ch[0] // want R14
}

// the len() test guards the wrong branch
func wrongBranch(choices []int) int {
	if len(choices) > 0 {
		return 0
	}
	return choices[0] // want R14
}

// an emptiness test whose body does not leave the block proves nothing
func noExit(choices []int) int {
	if len(choices) == 0 {
		choices = append(choices, 1)
	}
	return choices[0] // want R14
}

// the guard is on a different expression
func otherSlice(choices, other []int) int {
	if len(other) > 0 {
		return choices[0] // want R14
	}
	return 0
}

// a re-assignment drops the guard
func reassigned(choices, next []int) int {
	if len(choices) == 0 {
		return 0
	}
	choices = next
	return choices[0] // want R14
}

// a JSON-decoded "choices" value
func decoded(m map[string]interface{}) interface{} {
	return m["choices"].([]interface{})[0] // want R14
}

// else branch of a non-empty test
func elseBranch(choices []int) int {
	if len(choices) > 0 {
		return 0
	} else {
		return choices[0] // want R14
	}
}

// || guards nothing on its right side unless the left is an emptiness test
func orWrong(choices []int, ok bool) bool {
	return ok || choices[0] > 0 // want R14
}
