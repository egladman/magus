package price

// Round formats amount with two decimals.
func Round(amount float64) string {
	return strconv.FormatFloat(amount, 'f', 2, 64)
}
