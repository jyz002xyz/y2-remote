package indicator

// Texts of the sign. Title is the window's name for screen readers.
type signTexts struct{ Title, Shared, Stop string }

var textsEN = signTexts{
	Title:  "y2-remote: this screen is being shared",
	Shared: "This screen is being shared",
	Stop:   "Stop sharing",
}

func texts(japanese bool) signTexts {
	if japanese {
		return textsJA
	}
	return textsEN
}
