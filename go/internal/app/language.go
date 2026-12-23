package app

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// The pages and messages are written in English. For German, the texts of the
// pages are replaced when the app starts: a text without an entry in the
// dictionary is an error then, so no page can be half translated.

const (
	german  = "de"
	english = "en"
)

type languageKey struct{}

// setName is the SQL for the name of a set s in the language of the request.
// The catalog is in English, the German names come from the manufacturer.
func setName(ctx context.Context) string {
	if ctx.Value(languageKey{}) == german {
		return "coalesce(nullif(s.name_de, ''), s.name)"
	}
	return "s.name"
}

var languages = []option{{"", "Same as the browser"}, {german, "Deutsch"}, {english, "English"}}

// languageOf returns the choice of the user or the best one of the browser.
func languageOf(r *http.Request, u *User) string {
	if u != nil && u.Language != "" {
		return u.Language
	}
	accepted := r.Header.Get("Accept-Language")
	for tag := range strings.SplitSeq(accepted, ",") { // browsers sort by preference
		tag, _, _ = strings.Cut(tag, ";")
		tag, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
		if tag == german || tag == english {
			return tag
		}
	}
	return english
}

// translate returns text as it is if there is no translation: names and other
// data go through here too.
func translate(language, text string) string {
	if language == german {
		if t, ok := dictionary[text]; ok {
			return t
		}
	}
	return text
}

var (
	pagePiece = regexp.MustCompile(`(?s)\{\{.*?\}\}|<[^>]*>|[^<{]+`)
	// attributes with text for the reader
	pageAttribute = regexp.MustCompile(`(?s)\b(?:aria-label|placeholder|alt|name="description" content)="((?:\{\{.*?\}\}|[^"{])*)"`)
	pageAction    = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	actionText    = regexp.MustCompile(`\bt "([^"]*)"`)
)

// translatePage translates the source of a template.
func translatePage(source string) (string, error) {
	var missing []string
	text := func(s string) string {
		words := strings.Join(strings.Fields(s), " ")
		if !strings.ContainsFunc(words, unicode.IsLetter) {
			return s
		}
		t, ok := dictionary[words]
		if !ok {
			missing = append(missing, words)
		}
		before := s[:len(s)-len(strings.TrimLeftFunc(s, unicode.IsSpace))]
		after := s[len(strings.TrimRightFunc(s, unicode.IsSpace)):]
		return before + t + after
	}
	result := pagePiece.ReplaceAllStringFunc(source, func(piece string) string {
		switch {
		case strings.HasPrefix(piece, "{{"):
			return piece
		case !strings.HasPrefix(piece, "<"):
			return text(piece)
		}
		for _, m := range pageAttribute.FindAllStringSubmatch(piece, -1) {
			var value strings.Builder
			end := 0
			for _, action := range pageAction.FindAllStringIndex(m[1], -1) {
				value.WriteString(text(m[1][end:action[0]]) + m[1][action[0]:action[1]])
				end = action[1]
			}
			value.WriteString(text(m[1][end:]))
			piece = strings.Replace(piece, `="`+m[1]+`"`, `="`+value.String()+`"`, 1)
		}
		return piece
	})
	for _, m := range actionText.FindAllStringSubmatch(source, -1) {
		text(m[1]) // translated when the page is shown
	}
	if missing != nil {
		return "", fmt.Errorf("no translation for %q", missing)
	}
	return result, nil
}

// instructionTitle translates the titles that the worker has given.
func instructionTitle(language string, i Instruction) string {
	if i.SourceURL != "" && language == german {
		return strings.NewReplacer("Building instructions", "Bauanleitung", "Extra booklet", "Zusatzheft").Replace(i.Title)
	}
	if i.Title == ownFile {
		return translate(language, i.Title)
	}
	return i.Title
}

var passwordLength = "The password must have " + strconv.Itoa(minPassword) + " to 200 characters."

// dictionary has the German texts.
var dictionary = map[string]string{ //nolint:gosec // G101: texts about passwords, no passwords
	// Layout
	"– Brickstock": "– Brickstock",
	"Brickstock":   "Brickstock",
	"Inventory of LEGO sets: locations, building instructions and missing parts.": "Inventar für LEGO Sets: Standorte, Bauanleitungen und fehlende Teile.",
	"Skip to content": "Zum Inhalt",
	"Main menu":       "Hauptmenü",
	"Sets":            "Sets",
	"Missing":         "Fehlende",
	"parts":           "Teile",
	"Ordered":         "Bestellt",
	"More":            "Mehr",
	"Signed in as":    "Angemeldet als",
	"Sign out":        "Abmelden",
	"Location":        "Standort",
	"No location":     "Kein Standort",
	"Condition":       "Zustand",
	"Notes":           "Notizen",
	"Counted parts":   "Gezählte Teile",
	"of":              "von",
	"parts counted,":  "Teilen gezählt,",
	"missing":         "fehlen",
	"· LEGO":          "· LEGO",

	// Titles and lists of choices
	"Parts:":                    "Teile:",
	"Order":                     "Bestellung",
	"Order parts":               "Bestellen",
	"Orders":                    "Bestellungen",
	"Missing parts":             "Fehlende Teile",
	"Setup":                     "Einrichten",
	"Sign in":                   "Anmelden",
	"My account":                "Mein Konto",
	"Administration":            "Verwaltung",
	"Locations":                 "Standorte",
	"Error":                     "Fehler",
	"Built":                     "Gebaut",
	"Taken apart":               "Zerlegt",
	"Sealed":                    "Originalverpackt",
	"Child (look, count parts)": "Kind (ansehen, Teile zählen)",
	"Adult (add and edit)":      "Erwachsen (erfassen)",
	"Admin (everything)":        "Admin (alles)",
	"All":                       "Alle",
	"Open":                      "Offen",
	"Same as the browser":       "Wie der Browser",
	"Deutsch":                   "Deutsch",
	"English":                   "English",

	// Account, sign in, setup
	"Language":        "Sprache",
	"Change language": "Sprache ändern",
	"Password":        "Passwort",
	"Change password": "Passwort ändern",
	"Changing the password signs out all other devices.": "Nach dem Ändern des Passworts werden alle anderen Geräte abgemeldet.",
	"Current password":       "Bisheriges Passwort",
	"New password (at least": "Neues Passwort (mindestens",
	"Password (at least":     "Passwort (mindestens",
	"characters)":            "Zeichen)",
	"Create the first account. The setup code is in the log:": "Lege das erste Konto an. Den Einrichtungscode findest du im Log:",
	"docker compose logs web":                                 "docker compose logs web",
	"Setup code":                                              "Einrichtungscode",

	// Administration
	"Accounts":        "Konten",
	"Role":            "Rolle",
	"Change role":     "Rolle ändern",
	"Reset password":  "Passwort neu setzen",
	"New password":    "Neues Passwort",
	"Set":             "Setzen",
	"Delete account":  "Konto löschen",
	"Delete for good": "Endgültig löschen",
	"New account":     "Neues Konto",
	"Name":            "Name",
	"Create account":  "Konto anlegen",
	"Catalog":         "Katalog",
	"Not loaded yet.": "Noch nicht geladen.",
	"Last update:":    "Stand:",
	". It is updated automatically every week.": ". Er wird jede Woche automatisch aktualisiert.",
	"The update is running.":                    "Die Aktualisierung läuft gerade.",
	"Data:":                                     "Daten:",
	"Rebrickable":                               "Rebrickable",
	"Update now":                                "Jetzt aktualisieren",
	"Backup":                                    "Backup",
	"Contains everything: database with accounts, pictures and instructions. Keep the file safe and on another device.": "Enthält alles: Datenbank mit Konten, Bilder und Anleitungen. Bewahre die Datei sicher und auf einem anderen Gerät auf.",
	"Download backup": "Backup herunterladen",
	"Use “Back” in the browser to return to the form.": "Mit «Zurück» im Browser kommst du zum Formular.",
	"Go to the overview": "Zur Übersicht",

	"Restore a backup":          "Backup einspielen",
	"Backup restored":           "Backup eingespielt",
	"Code from the log":         "Code aus dem Log",
	"Backup file":               "Backup-Datei",
	"Your password":             "Dein Passwort",
	"Replace everything":        "Alles ersetzen",
	"This replaces everything:": "Das ersetzt alles:",
	"accounts, sets, counts, orders and instructions. What was added after the backup disappears. The current state is saved first, you can download it here afterwards.": "Konten, Sets, Zählungen, Bestellungen und Anleitungen. Was seit dem Backup dazugekommen ist, verschwindet. Der jetzige Stand wird vorher gespeichert, du kannst ihn danach hier herunterladen.",
	"Then everybody signs in again, with the accounts and passwords from the backup.":                                                                                     "Danach melden sich alle neu an, mit den Konten und Passwörtern aus dem Backup.",
	"With many instructions this takes some minutes. Keep the page open until then.":                                                                                      "Bei vielen Anleitungen dauert es einige Minuten. Lass die Seite so lange offen.",
	"Download the state from before the last restore":                                                                                                                     "Stand vor dem letzten Einspielen herunterladen",
	"Restore a backup instead": "Stattdessen ein Backup einspielen",
	"Brings the accounts, sets and instructions of another installation here.":     "Bringt Konten, Sets und Anleitungen einer anderen Installation hierher.",
	"Everything from the backup is here. Sign in with an account from the backup.": "Alles aus dem Backup ist da. Melde dich mit einem Konto aus dem Backup an.",

	// Locations
	"New location, e.g. basement": "Neuer Standort, z. B. Keller",
	"New location":                "Neuer Standort",
	"Add location":                "Hinzufügen",
	"Rename":                      "Umbenennen",
	"Delete":                      "Löschen",
	"Move sets to":                "Sets umziehen nach",
	"Please choose":               "Bitte wählen",
	"Delete location":             "Standort löschen",
	"No locations yet.":           "Noch keine Standorte.",

	// Missing parts and orders
	"Order missing parts": "Fehlende Teile bestellen",
	"part missing":        "Teil fehlt",
	"parts missing":       "Teile fehlen",
	"· Minifigure":        "· Minifigur",
	"on the way":          "unterwegs",
	"Nothing is missing. Missing parts appear here as soon as you have counted them in a set.": "Es fehlt nichts. Fehlende Teile erscheinen hier, sobald du sie bei einem Set gezählt hast.",
	"All orders":                 "Alle Bestellungen",
	"parts,":                     "Teile,",
	"Download the list:":         "Liste herunterladen:",
	"File":                       "Datei",
	"At":                         "Bei",
	"LEGO Pick a Brick":          "LEGO Pick a Brick",
	"choose “Upload list”":       "auf «Liste hochladen» gehen",
	", one file after the other": ", eine Datei nach der anderen",
	"If LEGO offers a file with unavailable parts, upload it here. These parts then go to the list for BrickLink.": "Bietet LEGO eine Datei mit nicht verfügbaren Teilen an, hier hochladen. Diese Teile kommen dann auf die Liste für BrickLink.",
	"CSV file from LEGO": "CSV-Datei von LEGO",
	"Read file":          "Einlesen",
	"Order at LEGO. Below CHF 12 there is a service fee.": "Bei LEGO bestellen. Unter 12 CHF kommt eine Servicegebühr dazu.",
	"Download the wanted list":                            "Wunschliste herunterladen",
	"At BrickLink, open":                                  "Bei BrickLink unter",
	"Want › Upload":                                       "Want › Upload",
	"and choose the format “BrickLink XML” and paste the content of the file.": "das Format «BrickLink XML» wählen und den Inhalt der Datei einfügen.",
	"When you look for sellers, check that they ship to Switzerland.":          "Bei der Händlersuche auf den Versand in die Schweiz achten.",
	"Search by hand": "Von Hand suchen",
	"These parts often have another number at BrickLink and are not in the wanted list. The link shows the numbers of the other catalogs.": "Diese Teile haben bei BrickLink oft eine andere Nummer und fehlen in der Wunschliste. Der Link zeigt die Nummern der anderen Kataloge.",
	"On the way":                       "Unterwegs",
	"Selected parts have arrived":      "Ausgewählte sind angekommen",
	"Selected parts are not available": "Ausgewählte sind nicht erhältlich",
	"Selected parts were not ordered":  "Ausgewählte doch nicht bestellt",
	"Everything has arrived":           "Alles ist angekommen",
	"This order is empty.":             "Diese Bestellung ist leer.",
	"Arrived":                          "Angekommen",
	"The parts have been added to the counts of the sets.": "Die Teile sind auf den Sets gebucht.",
	"Delete order": "Bestellung löschen",
	"What is still on the way counts as missing again. What has arrived stays counted.": "Was noch unterwegs ist, gilt dann wieder als fehlend. Angekommenes bleibt gebucht.",
	"New order":                "Neue Bestellung",
	"Empty":                    "Leer",
	", everything has arrived": ", alles angekommen",
	"No orders yet.":           "Noch keine Bestellungen.",
	"Previous orders":          "Bisherige Bestellungen",
	"There is nothing to order. Count the parts of a set first. What is already ordered does not appear here.": "Es gibt nichts zu bestellen. Zähle zuerst die Teile eines Sets. Was schon bestellt ist, erscheint hier nicht mehr.",
	"For which sets?": "Für welche Sets?",
	"Apply selection": "Auswahl übernehmen",
	"different parts have a LEGO number. You see whether LEGO still sells them when you upload the list.": "verschiedene Teile haben eine LEGO-Nummer. Ob LEGO sie noch verkauft, zeigt sich beim Hochladen der Liste.",
	"Prepare order for LEGO": "Bestellung für LEGO vorbereiten",
	"BrickLink":              "BrickLink",
	"different parts are not available at LEGO.":                "verschiedene Teile gibt es bei LEGO nicht.",
	"Order at LEGO first: what is missing there is added here.": "Bestelle am besten zuerst bei LEGO: Was dort fehlt, kommt noch hier dazu.",
	"Prepare order for BrickLink":                               "Bestellung für BrickLink vorbereiten",
	"Some parts were not available at LEGO. The offer changes.": "Einige Teile waren bei LEGO nicht erhältlich. Das Angebot ändert sich.",
	"Try LEGO again": "Wieder bei LEGO versuchen",

	// Counting parts
	"Found:":     "Gefunden:",
	"OK:":        "OK:",
	"OK":         "OK",
	"It is here": "Ist da",
	"Not saved yet. Check your input and the connection.": "Noch nicht gespeichert. Prüfe Eingabe und Verbindung.",
	"Back to the set": "Zurück zum Set",
	"Counting together? Everybody takes a color. The number shows what is still open.": "Zählt ihr zu mehreren? Jede Person nimmt eine Farbe. Die Zahl zeigt, was noch offen ist.",
	"All colors":                     "Alle Farben",
	"done":                           "fertig",
	"Saved":                          "Gespeichert",
	"The part list is being loaded.": "Die Teileliste wird gerade geladen.",
	"Reload the page":                "Seite neu laden",
	"The catalog has no part list for this set.": "Für dieses Set gibt es im Katalog keine Teileliste.",
	"You are signed out.":                        "Du bist abgemeldet.",
	"Sign in again":                              "Neu anmelden",
	", then you can go on counting here.":        ", dann kannst du hier weiterzählen.",
	"Filter parts":                               "Teile filtern",
	"Minifigure":                                 "Minifigur",
	"The rest is here":                           "Rest ist da",
	"Bricks":                                     "Bausteine",
	"No parts in this view.":                     "Keine Teile in dieser Ansicht.",
	"Everything at once":                         "Alles auf einmal",
	"Parts that are already counted stay as they are.": "Schon gezählte Teile bleiben, wie sie sind.",
	"All open parts in":       "Alle offenen Teile in",
	"are here":                "sind da",
	"All open parts are here": "Alle offenen Teile sind da",
	"This affects everybody who is counting.": "Das betrifft alle, die gerade mitzählen.",
	"Delete the count and start again":        "Zählung löschen und neu beginnen",

	// Sets
	"Add":       "Erfassen",
	"Add a set": "Set erfassen",
	"The catalog is not loaded yet. At the first start this takes a moment and needs the internet.": "Der Katalog ist noch nicht geladen. Beim ersten Start dauert das einen Moment und braucht Internet.",
	"Set number or name": "Setnummer oder Name",
	"Search":             "Suchen",
	"There are more results. Search more precisely, best with the number on the box.": "Es gibt weitere Treffer. Suche genauer, am besten mit der Nummer auf der Schachtel.",
	"This set is already in the inventory.":                                           "Dieses Set ist schon im Inventar.",
	"Already in the inventory":                                                        "Schon im Inventar",
	"Go to the set":                                                                   "Zum Set",
	"Nothing found.":                                                                  "Nichts gefunden.",
	"Picture of":                                                                      "Bild von",
	"Part list":                                                                       "Teileliste",
	"Count parts":                                                                     "Teile zählen",
	"The part list":                                                                   "Die Teileliste",
	"is not here yet.":                                                                "ist noch nicht da.",
	"Save":                                                                            "Speichern",
	"Remove set":                                                                      "Set entfernen",
	"The set is deleted from the inventory. Its instructions stay and are back when you add it again. Its count is deleted, and its parts disappear from all orders, even if they are still on the way.": "Das Set wird aus dem Inventar gelöscht. Seine Anleitungen bleiben gespeichert und sind wieder da, wenn du es neu erfasst. Seine Zählung wird gelöscht, und seine Teile verschwinden aus allen Bestellungen, auch wenn sie noch unterwegs sind.",
	"Remove for good": "Endgültig entfernen",
	"Added on":        "Erfasst am",
	"Instructions":    "Anleitungen",
	"The instructions are being looked up and downloaded from LEGO. This can take some minutes.": "Die Anleitungen werden gerade bei LEGO gesucht und geladen. Das kann einige Minuten dauern.",
	"The instructions could not be downloaded completely. The app tries again later.":            "Die Anleitungen konnten nicht vollständig geladen werden. Es wird später nochmals versucht.",
	"No instructions were found at LEGO for this set.":                                           "Bei LEGO wurde für dieses Set keine Anleitung gefunden.",
	"No instructions stored.":              "Keine Anleitung gespeichert.",
	"Upload a scan as PDF.":                "Lade einen Scan als PDF hoch.",
	"PDF,":                                 "PDF,",
	", uploaded by hand":                   ", selbst hochgeladen",
	"The file is deleted from the server.": "Die Datei wird vom Server gelöscht.",
	"PDF file":                             "PDF-Datei",
	"Upload PDF":                           "PDF hochladen",
	"Search at LEGO again":                 "Nochmals bei LEGO suchen",
	"Number, name, theme, note":            "Nummer, Name, Thema, Notiz",
	"Everywhere":                           "Überall",
	"All conditions":                       "Alle Zustände",
	"Incomplete":                           "Unvollständig",
	"No instructions":                      "Ohne Anleitung",
	"Complete":                             "Vollständig",
	"Not counted":                          "Nicht gezählt",
	"No sets found.":                       "Keine Sets gefunden.",

	ownFile: "Eigene Datei",

	// Messages
	"Choose a backup file.":                                      "Wähle eine Backup-Datei.",
	"The file is too large. The limit is 20 GB.":                 "Die Datei ist zu gross. Erlaubt sind 20 GB.",
	"The backup could not be restored. The log has the details.": "Das Backup liess sich nicht einspielen. Details stehen im Log.",
	passwordLength: "Das Passwort muss " + strconv.Itoa(minPassword) + " bis 200 Zeichen lang sein.",
	"The file is missing on the server. Search for it again on the page of the set.": "Die Datei fehlt auf dem Server. Suche sie beim Set nochmals.",
	"The form is incomplete.":                                "Das Formular ist unvollständig.",
	"The form is incomplete or too large.":                   "Das Formular ist unvollständig oder zu gross.",
	"Choose a PDF file.":                                     "Wähle eine PDF-Datei.",
	"This is not a PDF file.":                                "Das ist keine PDF-Datei.",
	"The file is too large. The limit is 1 GB.":              "Die Datei ist zu gross. Erlaubt ist 1 GB.",
	"The upload was interrupted.":                            "Der Upload wurde unterbrochen.",
	"The catalog is being loaded. Try again in a minute.":    "Der Katalog wird gerade geladen. Versuche es in einer Minute nochmals.",
	"Invalid choice.":                                        "Ungültige Auswahl.",
	"There is nothing to order for this selection.":          "Für diese Auswahl gibt es nichts zu bestellen.",
	"Select parts first.":                                    "Wähle zuerst Teile aus.",
	"Choose the CSV file from LEGO.":                         "Wähle die CSV-Datei von LEGO.",
	"This is not a readable CSV file.":                       "Das ist keine lesbare CSV-Datei.",
	"This is not the file with unavailable parts from LEGO.": "Das ist nicht die Datei mit den nicht verfügbaren Teilen von LEGO.",
	"None of the parts in the file belongs to this order.":   "Keines der Teile in der Datei gehört zu dieser Bestellung.",
	"A number is missing.":                                   "Es fehlt eine Zahl.",
	"Somebody else has counted this part in the meantime. Go back, reload the page and compare the numbers.": "Jemand anders hat dieses Teil inzwischen gezählt. Geh zurück, lade die Seite neu und vergleiche die Zahlen.",
	"Somebody else has counted this part in the meantime. Their number:":                                     "Jemand anders hat dieses Teil inzwischen gezählt. Die neue Zahl:",
	"open":                                                                  "offen",
	"To use yours instead, save it again.":                                  "Soll deine gelten, speichere sie nochmals.",
	"Enter a number of 0 or more.":                                          "Gib eine Zahl ab 0 ein.",
	"You are not allowed to do this.":                                       "Dafür fehlt dir die Berechtigung.",
	"This does not exist (any more).":                                       "Das gibt es nicht (mehr).",
	"This name is already taken.":                                           "Diesen Namen gibt es schon.",
	"There are still sets here. Choose where to move them.":                 "Hier sind noch Sets. Wähle, wohin sie umziehen.",
	"At least one admin must remain.":                                       "Es muss mindestens ein Admin übrig bleiben.",
	"The input contains invalid characters.":                                "Die Eingabe enthält ungültige Zeichen.",
	"The search text is too long.":                                          "Der Suchtext ist zu lang.",
	"The name must have 1 to 60 characters.":                                "Der Name muss 1 bis 60 Zeichen lang sein.",
	"The password has just been changed. Sign in again.":                    "Das Passwort wurde gerade geändert. Melde dich neu an.",
	"The setup code is wrong. It is in the log of the container.":           "Der Einrichtungscode stimmt nicht. Er steht im Log des Containers.",
	"Name or password is too long.":                                         "Name oder Passwort ist zu lang.",
	"Too many sign-ins at the same time. Try again in a moment.":            "Zu viele Anmeldungen gleichzeitig. Versuche es gleich nochmals.",
	"Too many attempts. Wait a minute.":                                     "Zu viele Versuche. Warte eine Minute.",
	"Name or password is wrong.":                                            "Name oder Passwort stimmt nicht.",
	"The current password is wrong.":                                        "Das bisherige Passwort stimmt nicht.",
	"The catalog is less than a day old. It must not be loaded more often.": "Der Katalog ist weniger als einen Tag alt. Öfter darf er nicht geladen werden.",
	"Change your own password under “My account”.":                          "Dein eigenes Passwort änderst du unter «Mein Konto».",
	"The note can have at most 2000 characters.":                            "Die Notiz darf höchstens 2000 Zeichen lang sein.",
	"This location does not exist any more.":                                "Diesen Standort gibt es nicht mehr.",
	"Something went wrong. The log has the details.":                        "Da ist etwas schiefgelaufen. Details stehen im Log.",
}
