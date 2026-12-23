package app

import (
	"strings"
	"unicode"
)

// places are common names of locations, German and English. If several fit, the
// first one is used.
var places = [][2]string{
	{"Zimmer", "Room"}, {"Kinderzimmer", "Children's room"}, {"Wohnzimmer", "Living room"}, {"Stube", "Living room"},
	{"Schlafzimmer", "Bedroom"}, {"Elternzimmer", "Parents' room"}, {"Gästezimmer", "Guest room"},
	{"Spielzimmer", "Playroom"}, {"Arbeitszimmer", "Study"}, {"Büro", "Office"}, {"Esszimmer", "Dining room"},
	{"Küche", "Kitchen"}, {"Badezimmer", "Bathroom"}, {"Bad", "Bathroom"}, {"Bastelraum", "Hobby room"},
	{"Hobbyraum", "Hobby room"}, {"Keller", "Basement"}, {"Keller", "Cellar"}, {"Estrich", "Attic"},
	{"Dachboden", "Attic"}, {"Garage", "Garage"}, {"Lager", "Storage"}, {"Abstellraum", "Storage room"},
	{"Flur", "Hallway"}, {"Gang", "Hallway"}, {"Korridor", "Hallway"}, {"Eingang", "Entrance"}, {"Balkon", "Balcony"},
	{"Schrank", "Cupboard"}, {"Kasten", "Cupboard"}, {"Kleiderschrank", "Wardrobe"}, {"Vitrine", "Display cabinet"},
	{"Regal", "Shelf"}, {"Gestell", "Shelf"}, {"Bücherregal", "Bookshelf"}, {"Schublade", "Drawer"},
	{"Kiste", "Box"}, {"Schachtel", "Box"}, {"Karton", "Box"}, {"Koffer", "Suitcase"}, {"Fach", "Compartment"},
	{"Tisch", "Table"}, {"Schreibtisch", "Desk"}, {"Schule", "School"}, {"Ferienhaus", "Holiday home"},
	{"Ferienwohnung", "Holiday flat"}, {"Ausgeliehen", "Lent"},
	{"oben", "upstairs"}, {"unten", "downstairs"}, {"links", "left"}, {"rechts", "right"},
}

// placeName translates a location that consists of common names and numbers,
// and the room of a person. Everything else stays as the family wrote it.
func placeName(language, name string) string {
	from, to := 0, 1
	if language != english {
		from, to = 1, 0
	}
	find := func(s string) (string, bool) {
		for _, p := range places {
			if strings.EqualFold(p[from], s) {
				return p[to], true
			}
		}
		return "", false
	}
	if t, ok := find(name); ok {
		return t
	}
	words := strings.Fields(name)
	if known, ok := placeWords(words, find); ok {
		return known
	}
	if len(words) < 2 {
		return name
	}
	if language == english {
		if !strings.EqualFold(words[0], "Zimmer") {
			return name
		}
		person := words[1:]
		if len(person) > 1 && strings.EqualFold(person[0], "von") {
			person = person[1:]
		}
		// Not "Zimmer 2 hinten" or "Zimmer im Keller".
		for _, w := range person {
			if _, place := find(w); place || !unicode.IsUpper([]rune(w)[0]) {
				return name
			}
		}
		return strings.Join(person, " ") + "'s room"
	}
	last := len(words) - 1
	person, ok := strings.CutSuffix(strings.Join(words[:last], " "), "'s")
	if ok && strings.EqualFold(words[last], "room") {
		return "Zimmer " + person
	}
	return name
}

// placeWords translates names such as "Keller Regal 2", if every part is known.
// English names have up to two words.
func placeWords(words []string, find func(string) (string, bool)) (string, bool) {
	var result []string
	found := false
	for i := 0; i < len(words); {
		if !strings.ContainsFunc(words[i], unicode.IsLetter) || len(words[i]) == 1 {
			result = append(result, words[i])
			i++
			continue
		}
		n := min(2, len(words)-i)
		t, ok := find(strings.Join(words[i:i+n], " "))
		if !ok {
			n = 1
			t, ok = find(words[i])
		}
		if !ok {
			return "", false
		}
		found = true
		result = append(result, t)
		i += n
	}
	return strings.Join(result, " "), found
}
