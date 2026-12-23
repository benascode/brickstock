package app

import "strings"

// Colors and themes of the catalog in German. Names of parts stay in English:
// the shops use them too.

var (
	colorFinishes = [][2]string{
		{"Glitter Trans-", "Glitzer-Transparent "}, {"Opal Trans-", "Opal-Transparent "}, {"Trans-", "Transparent "},
		{"Pearl ", "Perl "}, {"Chrome ", "Chrom "}, {"Metallic ", "Metallic "}, {"Flat ", "Matt "}, {"Neon ", "Neon "},
		{"Vintage ", "Vintage "}, {"Duplo ", "Duplo "}, {"Fabuland ", "Fabuland "}, {"Clikits ", "Clikits "},
		{"Modulex Foil ", "Modulex Folie "}, {"Modulex Tile ", "Modulex Kachel "}, {"Modulex ", "Modulex "}, {"HO ", "HO "},
		{"Two-tone ", "Zweifarbig "}, {"Glitter ", "Glitzer "},
	}
	colorNames = map[string]string{
		"[No Color/Any Color]": "[Keine/beliebige Farbe]", "[Unknown]": "[Unbekannt]", "Clear": "Klar",
		"Black": "Schwarz", "White": "Weiss", "Milky White": "Milchweiss", "Metal": "Metall",
		"Gray": "Grau", "Light Gray": "Hellgrau", "Dark Gray": "Dunkelgrau", "Very Light Gray": "Sehr hellgrau",
		"Bluish Gray": "Blaugrau", "Light Bluish Gray": "Hellblaugrau", "Dark Bluish Gray": "Dunkelblaugrau",
		"Very Light Bluish Gray": "Sehr helles Blaugrau", "Charcoal Gray": "Anthrazit", "Blue-gray": "Blaugrau",
		"Blue": "Blau", "Light Blue": "Hellblau", "Very Lt Blue": "Sehr hellblau", "Medium Blue": "Mittelblau",
		"Dark Blue": "Dunkelblau", "Bright Light Blue": "Leuchtend Hellblau", "Sky Blue": "Himmelblau",
		"Royal Blue": "Königsblau", "Light Royal Blue": "Helles Königsblau", "Sand Blue": "Sandblau",
		"Pastel Blue": "Pastellblau", "Teal Blue": "Petrolblau", "Maersk Blue": "Maersk-Blau", "Cyan": "Cyan",
		"Azure": "Azurblau", "Dark Azure": "Dunkelazurblau", "Medium Azure": "Mittelazurblau",
		"Turquoise": "Türkis", "Light Turquoise": "Helltürkis", "Dark Turquoise": "Dunkeltürkis",
		"Aqua": "Aqua", "Light Aqua": "Hellaqua", "Dark Aqua": "Dunkelaqua", "Aqua Green": "Aquagrün",
		"Green": "Grün", "Light Green": "Hellgrün", "Medium Green": "Mittelgrün", "Dark Green": "Dunkelgrün",
		"Bright Green": "Leuchtend Grün", "Light Bright Green": "Leuchtend Hellgrün", "Sand Green": "Sandgrün",
		"Dark Sand Green": "Dunkelsandgrün", "Pastel Green": "Pastellgrün", "Yellowish Green": "Gelbgrün",
		"Olive Green": "Olivgrün", "Dark Olive Green": "Dunkelolivgrün",
		"Lime": "Limette", "Light Lime": "Helllimette", "Medium Lime": "Mittellimette", "Dark Lime": "Dunkellimette",
		"Yellow": "Gelb", "Light Yellow": "Hellgelb", "Bright Light Yellow": "Leuchtend Hellgelb",
		"Vibrant Yellow": "Knallgelb", "Fire Yellow": "Feuergelb", "Ochre Yellow": "Ockergelb", "Lemon": "Zitrone", "Curry": "Curry",
		"Orange": "Orange", "Light Orange": "Hellorange", "Very Light Orange": "Sehr hellorange",
		"Medium Orange": "Mittelorange", "Dark Orange": "Dunkelorange", "Bright Light Orange": "Leuchtend Hellorange",
		"Earth Orange": "Erdorange", "Rust Orange": "Rostorange", "Reddish Orange": "Rotorange",
		"Bright Reddish Orange": "Leuchtend Rotorange", "Warm Yellowish Orange": "Warmes Gelborange",
		"Flame Yellowish Orange": "Flammen-Gelborange", "Coral": "Koralle", "Salmon": "Lachs", "Light Salmon": "Helllachs",
		"Red": "Rot", "Medium Red": "Mittelrot", "Dark Red": "Dunkelrot", "Sand Red": "Sandrot", "Pink Red": "Rosarot",
		"Rust": "Rost", "Terracotta": "Terrakotta", "Rose": "Rosé",
		"Pink": "Rosa", "Light Pink": "Hellrosa", "Bright Pink": "Leuchtend Rosa", "Dark Pink": "Dunkelrosa",
		"Medium Dark Pink": "Mitteldunkelrosa", "Warm Pink": "Warmes Rosa", "Magenta": "Magenta",
		"Purple": "Lila", "Light Purple": "Helllila", "Medium Purple": "Mittellila", "Dark Purple": "Dunkellila",
		"Sand Purple": "Sandlila", "Violet": "Violett", "Light Violet": "Hellviolett", "Medium Violet": "Mittelviolett",
		"Blue Violet": "Blauviolett", "Dark Blue-Violet": "Dunkelblauviolett", "Medium Bluish Violet": "Mittelblauviolett",
		"Lavender": "Lavendel", "Medium Lavender": "Mittellavendel", "Light Lilac": "Hellflieder", "Reddish Lilac": "Rotflieder",
		"Brown": "Braun", "Light Brown": "Hellbraun", "Medium Brown": "Mittelbraun", "Dark Brown": "Dunkelbraun",
		"Reddish Brown": "Rotbraun", "Sienna Brown": "Sienabraun", "Umber Brown": "Umbrabraun",
		"Tan": "Beige", "Light Tan": "Hellbeige", "Dark Tan": "Dunkelbeige", "Warm Tan": "Warmes Beige", "Buff": "Sandgelb",
		"Nougat": "Nougat", "Light Nougat": "Hellnougat", "Medium Nougat": "Mittelnougat", "Dark Nougat": "Dunkelnougat",
		"Gold": "Gold", "Light Gold": "Hellgold", "Dark Gold": "Dunkelgold", "Reddish Gold": "Rotgold",
		"Silver": "Silber", "Copper": "Kupfer", "Titanium": "Titan", "Antique Brass": "Antikmessing",
		"Black IR Lens": "Schwarz (Infrarot-Linse)", "Glow In Dark Opaque": "Nachtleuchtend, deckend",
		"Glow In Dark Trans": "Nachtleuchtend, transparent", "Glow in Dark White": "Nachtleuchtend Weiss",
		"Speckle Black-Copper": "Schwarz-Kupfer gesprenkelt", "Speckle Black-Silver": "Schwarz-Silber gesprenkelt",
		"Speckle Black-Gold": "Schwarz-Gold gesprenkelt", "Speckle DBGray-Silver": "Dunkelblaugrau-Silber gesprenkelt",
	}

	// Only general terms: names such as City or Creator are the same in German.
	themeNames = map[string]string{
		"Activity Books": "Beschäftigungsbücher", "Activity Books with LEGO Parts": "Beschäftigungsbücher mit LEGO Teilen",
		"Airport": "Flughafen", "Arctic": "Arktis", "Audio and Visual Media": "Audio und Video",
		"Bag and Luggage Tags": "Taschen- und Kofferanhänger", "Bags, Totes, & Luggage": "Taschen und Koffer",
		"Basic": "Grundbausteine", "Basic Set": "Grundset", "Boat": "Schiffe", "Books": "Bücher", "Building": "Gebäude",
		"Building Set with People": "Bausatz mit Figuren", "Bulk Bricks": "Lose Steine", "Cargo": "Fracht", "Castle": "Burg",
		"Chinese (Lunar) New Year": "Chinesisches Neujahr", "Chinese Traditional Festivals": "Chinesische Feste",
		"Christmas": "Weihnachten", "Classic Castle": "Klassische Burg", "Classic Space": "Klassischer Weltraum",
		"Clocks and Watches": "Uhren", "Clothing & Footwear": "Kleider und Schuhe", "Coast Guard": "Küstenwache",
		"Collectible Minifigures": "Minifiguren zum Sammeln", "Competition": "Wettkampf", "Construction": "Baustelle",
		"Desert": "Wüste", "Designer Sets": "Designer-Sets", "Dinosaurs": "Dinosaurier", "Divers": "Taucher", "Dolls": "Puppen",
		"Easter": "Ostern", "Educational and Dacta": "Schule und Dacta", "Farm": "Bauernhof", "Ferries": "Fähren",
		"Fire": "Feuerwehr", "Games": "Spiele", "Gas Station": "Tankstelle", "Gear": "Zubehör", "Gears": "Zahnräder",
		"Harbor": "Hafen", "Hockey": "Eishockey", "Hospital": "Spital", "Houseware": "Haushalt", "Ideas Books": "Ideenbücher",
		"Jungle": "Dschungel", "Key Chain": "Schlüsselanhänger", "Learning": "Lernen", "Magnets": "Magnete",
		"Modular Buildings": "Modulare Gebäude", "Mosaic": "Mosaik", "Non-fiction Books": "Sachbücher", "Off-Road": "Gelände",
		"Other": "Andere", "Pirates": "Piraten", "Planes": "Flugzeuge", "Plush Toys": "Plüschtiere", "Police": "Polizei",
		"Posters and Art Prints": "Poster und Kunstdrucke", "Promotional": "Werbung", "Race": "Rennen", "Rattles": "Rasseln",
		"Role Play Toys and Costumes": "Rollenspiel und Kostüme", "Sculptures": "Skulpturen", "Seasonal": "Feste und Jahreszeiten",
		"Service Packs": "Ersatzteilpackungen", "Soccer": "Fussball", "Space": "Weltraum", "Space Port": "Raumhafen",
		"Sports": "Sport", "Stationery and Office Supplies": "Schreibwaren und Büro", "Storage": "Aufbewahrung",
		"Story Books": "Geschichtenbücher", "Supplemental": "Ergänzung", "Tabletop Games and Puzzles": "Brettspiele und Puzzles",
		"Traffic": "Verkehr", "Train": "Eisenbahn", "Trains": "Züge", "Universal Building Set": "Universalbaukasten",
		"Value Packs": "Sparpackungen", "Vehicle": "Fahrzeuge", "Video Games and Accessories": "Videospiele und Zubehör",
		"Vikings": "Wikinger", "Villains": "Bösewichte",
	}
)

func colorText(language, name string) string {
	if language != german {
		return name
	}
	if t, ok := colorNames[name]; ok {
		return t
	}
	for _, f := range colorFinishes {
		if rest, ok := strings.CutPrefix(name, f[0]); ok {
			return f[1] + colorText(language, rest)
		}
	}
	return name
}

// themeText translates a theme with its parents, such as "City / Police".
func themeText(language, name string) string {
	if language != german {
		return name
	}
	parts := strings.Split(name, " / ")
	for i, p := range parts {
		if t, ok := themeNames[p]; ok {
			parts[i] = t
		}
	}
	return strings.Join(parts, " / ")
}

// themesLike returns the themes whose German name contains the text.
func themesLike(text string) []string {
	found := []string{}
	for name, t := range themeNames {
		if text != "" && strings.Contains(strings.ToLower(t), strings.ToLower(text)) {
			found = append(found, name)
		}
	}
	return found
}
