package todolist

// LimitClosed keeps every open row and the first limit closed rows in input order. boundary is
// the last retained closed row when more cold rows remain. It is the count-bounded counterpart
// of Select and shares its continuation-cursor contract.
func LimitClosed[T any](rows []T, limit int, closed func(T) bool) (selected []T, boundary T, more bool) {
	if len(rows) == 0 {
		return rows, boundary, false
	}
	keep := make([]bool, len(rows))
	count := 0
	for i, row := range rows {
		isClosed := closed(row)
		if !isClosed || count < limit {
			keep[i] = true
			if isClosed {
				boundary, count = row, count+1
			}
		} else {
			more = true
		}
	}
	if !more {
		return rows, boundary, false
	}
	selected = make([]T, 0, len(rows)-1)
	for i, row := range rows {
		if keep[i] {
			selected = append(selected, row)
		}
	}
	return selected, boundary, true
}
