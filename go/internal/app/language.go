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

// The pages and messages are written in German. For English, the texts of the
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

var languages = []option{{"", "Wie der Browser"}, {german, "Deutsch"}, {english, "English"}}

// languageOf returns the choice of the user or the best one of the browser.
func languageOf(r *http.Request, u *User) string {
	if u != nil && u.Language != "" {
		return u.Language
	}
	accepted := r.Header.Get("Accept-Language")
	if accepted == "" {
		return german
	}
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
	if language == english {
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
	if i.SourceURL != "" && language == english {
		return strings.NewReplacer("Bauanleitung", "Building instructions", "Zusatzheft", "Extra booklet").Replace(i.Title)
	}
	if i.Title == ownFile {
		return translate(language, i.Title)
	}
	return i.Title
}

var passwordLength = "Das Passwort muss " + strconv.Itoa(minPassword) + " bis 200 Zeichen lang sein."

var dictionary = map[string]string{
	// Layout
	"– Brickstock": "– Brickstock",
	"Brickstock":   "Brickstock",
	"Inventar für LEGO Sets: Standorte, Bauanleitungen und fehlende Teile.": "Inventory of LEGO sets: locations, building instructions and missing parts.",
	"Zum Inhalt":      "Skip to content",
	"Hauptmenü":       "Main menu",
	"Sets":            "Sets",
	"Fehlende":        "Missing",
	"Teile":           "parts",
	"Bestellt":        "Orders",
	"Mehr":            "More",
	"Angemeldet als":  "Signed in as",
	"Abmelden":        "Sign out",
	"Standort":        "Location",
	"Kein Standort":   "No location",
	"Zustand":         "Condition",
	"Notizen":         "Notes",
	"Gezählte Teile":  "Counted parts",
	"von":             "of",
	"Teilen gezählt,": "parts counted,",
	"fehlen":          "missing",
	"· LEGO":          "· LEGO",

	// Titles and lists of choices
	"Teile:":                       "Parts:",
	"Bestellung":                   "Order",
	"Bestellen":                    "Order parts",
	"Bestellungen":                 "Orders",
	"Fehlende Teile":               "Missing parts",
	"Einrichten":                   "Setup",
	"Anmelden":                     "Sign in",
	"Mein Konto":                   "My account",
	"Verwaltung":                   "Administration",
	"Standorte":                    "Locations",
	"Fehler":                       "Error",
	"Gebaut":                       "Built",
	"Zerlegt":                      "Taken apart",
	"Originalverpackt":             "Sealed",
	"Kind (ansehen, Teile zählen)": "Child (look, count parts)",
	"Erwachsen (erfassen)":         "Adult (add and edit)",
	"Admin (alles)":                "Admin (everything)",
	"Alle":                         "All",
	"Offen":                        "Open",
	"Fehlend":                      "Missing",
	"Wie der Browser":              "Same as the browser",
	"Deutsch":                      "Deutsch",
	"English":                      "English",

	// Account, sign in, setup
	"Sprache":         "Language",
	"Sprache ändern":  "Change language",
	"Passwort":        "Password",
	"Passwort ändern": "Change password",
	"Nach dem Ändern des Passworts werden alle anderen Geräte abgemeldet.": "Changing the password signs out all other devices.",
	"Bisheriges Passwort":        "Current password",
	"Neues Passwort (mindestens": "New password (at least",
	"Passwort (mindestens":       "Password (at least",
	"Zeichen)":                   "characters)",
	"Lege das erste Konto an. Den Einrichtungscode findest du im Log:": "Create the first account. The setup code is in the log:",
	"docker compose logs web": "docker compose logs web",
	"Einrichtungscode":        "Setup code",

	// Administration
	"Konten":              "Accounts",
	"Rolle":               "Role",
	"Rolle ändern":        "Change role",
	"Passwort neu setzen": "Reset password",
	"Neues Passwort":      "New password",
	"Setzen":              "Set",
	"Konto löschen":       "Delete account",
	"Endgültig löschen":   "Delete for good",
	"Neues Konto":         "New account",
	"Name":                "Name",
	"Konto anlegen":       "Create account",
	"Katalog":             "Catalog",
	"Noch nicht geladen.": "Not loaded yet.",
	"Stand:":              "Last update:",
	". Er wird jede Woche automatisch aktualisiert.": ". It is updated automatically every week.",
	"Die Aktualisierung läuft gerade.":               "The update is running.",
	"Daten:":                                         "Data:",
	"Rebrickable":                                    "Rebrickable",
	"Jetzt aktualisieren":                            "Update now",
	"Backup":                                         "Backup",
	"Enthält alles: Datenbank mit Konten, Bilder und Anleitungen. Bewahre die Datei sicher und auf einem anderen Gerät auf.": "Contains everything: database with accounts, pictures and instructions. Keep the file safe and on another device.",
	"Backup herunterladen":                            "Download backup",
	"Mit «Zurück» im Browser kommst du zum Formular.": "Use “Back” in the browser to return to the form.",
	"Zur Übersicht":                                   "Go to the overview",

	"Backup einspielen":  "Restore a backup",
	"Backup eingespielt": "Backup restored",
	"Code aus dem Log":   "Code from the log",
	"Backup-Datei":       "Backup file",
	"Dein Passwort":      "Your password",
	"Alles ersetzen":     "Replace everything",
	"Das ersetzt alles:": "This replaces everything:",
	"Konten, Sets, Zählungen, Bestellungen und Anleitungen. Was seit dem Backup dazugekommen ist, verschwindet. Der jetzige Stand wird vorher gespeichert, du kannst ihn danach hier herunterladen.": "accounts, sets, counts, orders and instructions. What was added after the backup disappears. The current state is saved first, you can download it here afterwards.",
	"Danach melden sich alle neu an, mit den Konten und Passwörtern aus dem Backup.":                                                                                                                 "Then everybody signs in again, with the accounts and passwords from the backup.",
	"Bei vielen Anleitungen dauert es einige Minuten. Lass die Seite so lange offen.":                                                                                                                "With many instructions this takes some minutes. Keep the page open until then.",
	"Stand vor dem letzten Einspielen herunterladen":                                                                                                                                                 "Download the state from before the last restore",
	"Stattdessen ein Backup einspielen":                                          "Restore a backup instead",
	"Bringt Konten, Sets und Anleitungen einer anderen Installation hierher.":    "Brings the accounts, sets and instructions of another installation here.",
	"Alles aus dem Backup ist da. Melde dich mit einem Konto aus dem Backup an.": "Everything from the backup is here. Sign in with an account from the backup.",

	// Locations
	"Neuer Standort, z. B. Keller": "New location, e.g. basement",
	"Neuer Standort":               "New location",
	"Hinzufügen":                   "Add",
	"Umbenennen":                   "Rename",
	"Löschen":                      "Delete",
	"Sets umziehen nach":           "Move sets to",
	"Bitte wählen":                 "Please choose",
	"Standort löschen":             "Delete location",
	"Noch keine Standorte.":        "No locations yet.",

	// Missing parts and orders
	"Fehlende Teile bestellen": "Order missing parts",
	"Teil fehlt":               "part missing",
	"Teile fehlen":             "parts missing",
	"· Minifigur":              "· Minifigure",
	"unterwegs":                "on the way",
	"Es fehlt nichts. Fehlende Teile erscheinen hier, sobald du sie bei einem Set gezählt hast.": "Nothing is missing. Missing parts appear here as soon as you have counted them in a set.",
	"Alle Bestellungen":             "All orders",
	"Teile,":                        "parts,",
	"Liste herunterladen:":          "Download the list:",
	"Datei":                         "File",
	"Bei":                           "At",
	"LEGO Pick a Brick":             "LEGO Pick a Brick",
	"auf «Liste hochladen» gehen":   "choose “Upload list”",
	", eine Datei nach der anderen": ", one file after the other",
	"Bietet LEGO eine Datei mit nicht verfügbaren Teilen an, hier hochladen. Diese Teile kommen dann auf die Liste für BrickLink.": "If LEGO offers a file with unavailable parts, upload it here. These parts then go to the list for BrickLink.",
	"CSV-Datei von LEGO": "CSV file from LEGO",
	"Einlesen":           "Read file",
	"Bei LEGO bestellen. Unter 12 CHF kommt eine Servicegebühr dazu.": "Order at LEGO. Below CHF 12 there is a service fee.",
	"Wunschliste herunterladen":                                       "Download the wanted list",
	"Bei BrickLink unter":                                             "At BrickLink, open",
	"Want › Upload":                                                   "Want › Upload",
	"das Format «BrickLink XML» wählen und den Inhalt der Datei einfügen.": "and choose the format “BrickLink XML” and paste the content of the file.",
	"Bei der Händlersuche auf den Versand in die Schweiz achten.":          "When you look for sellers, check that they ship to Switzerland.",
	"Von Hand suchen": "Search by hand",
	"Diese Teile haben bei BrickLink oft eine andere Nummer und fehlen in der Wunschliste. Der Link zeigt die Nummern der anderen Kataloge.": "These parts often have another number at BrickLink and are not in the wanted list. The link shows the numbers of the other catalogs.",
	"Unterwegs":                            "On the way",
	"Ausgewählte sind angekommen":          "Selected parts have arrived",
	"Ausgewählte sind nicht erhältlich":    "Selected parts are not available",
	"Ausgewählte doch nicht bestellt":      "Selected parts were not ordered",
	"Alles ist angekommen":                 "Everything has arrived",
	"Diese Bestellung ist leer.":           "This order is empty.",
	"Angekommen":                           "Arrived",
	"Die Teile sind auf den Sets gebucht.": "The parts have been added to the counts of the sets.",
	"Bestellung löschen":                   "Delete order",
	"Was noch unterwegs ist, gilt dann wieder als fehlend. Angekommenes bleibt gebucht.": "What is still on the way counts as missing again. What has arrived stays counted.",
	"Neue Bestellung":          "New order",
	"Leer":                     "Empty",
	", alles angekommen":       ", everything has arrived",
	"Noch keine Bestellungen.": "No orders yet.",
	"Bisherige Bestellungen":   "Previous orders",
	"Es gibt nichts zu bestellen. Zähle zuerst die Teile eines Sets. Was schon bestellt ist, erscheint hier nicht mehr.": "There is nothing to order. Count the parts of a set first. What is already ordered does not appear here.",
	"Für welche Sets?":   "For which sets?",
	"Auswahl übernehmen": "Apply selection",
	"verschiedene Teile haben eine LEGO-Nummer. Ob LEGO sie noch verkauft, zeigt sich beim Hochladen der Liste.": "different parts have a LEGO number. You see whether LEGO still sells them when you upload the list.",
	"Bestellung für LEGO vorbereiten":            "Prepare order for LEGO",
	"BrickLink":                                  "BrickLink",
	"verschiedene Teile gibt es bei LEGO nicht.": "different parts are not available at LEGO.",
	"Bestelle am besten zuerst bei LEGO: Was dort fehlt, kommt noch hier dazu.": "Order at LEGO first: what is missing there is added here.",
	"Bestellung für BrickLink vorbereiten":                                      "Prepare order for BrickLink",
	"Einige Teile waren bei LEGO nicht erhältlich. Das Angebot ändert sich.":    "Some parts were not available at LEGO. The offer changes.",
	"Wieder bei LEGO versuchen":                                                 "Try LEGO again",

	// Counting parts
	"Gefunden:": "Found:",
	"OK:":       "OK:",
	"OK":        "OK",
	"Ist da":    "It is here",
	"Noch nicht gespeichert. Prüfe Eingabe und Verbindung.": "Not saved yet. Check your input and the connection.",
	"Zurück zum Set": "Back to the set",
	"Zählt ihr zu mehreren? Jede Person nimmt eine Farbe. Die Zahl zeigt, was noch offen ist.": "Counting together? Everybody takes a color. The number shows what is still open.",
	"Alle Farben":                         "All colors",
	"fertig":                              "done",
	"Gespeichert":                         "Saved",
	"Die Teileliste wird gerade geladen.": "The part list is being loaded.",
	"Seite neu laden":                     "Reload the page",
	"Für dieses Set gibt es im Katalog keine Teileliste.": "The catalog has no part list for this set.",
	"Du bist abgemeldet.":                 "You are signed out.",
	"Neu anmelden":                        "Sign in again",
	", dann kannst du hier weiterzählen.": ", then you can go on counting here.",
	"Teile filtern":                       "Filter parts",
	"Minifigur":                           "Minifigure",
	"Rest ist da":                         "The rest is here",
	"Bausteine":                           "Bricks",
	"Keine Teile in dieser Ansicht.":      "No parts in this view.",
	"Alles auf einmal":                    "Everything at once",
	"Schon gezählte Teile bleiben, wie sie sind.": "Parts that are already counted stay as they are.",
	"Alle offenen Teile in":                       "All open parts in",
	"sind da":                                     "are here",
	"Alle offenen Teile sind da":                  "All open parts are here",
	"Das betrifft alle, die gerade mitzählen.":    "This affects everybody who is counting.",
	"Zählung löschen und neu beginnen":            "Delete the count and start again",

	// Sets
	"Erfassen":     "Add",
	"Set erfassen": "Add a set",
	"Der Katalog ist noch nicht geladen. Beim ersten Start dauert das einen Moment und braucht Internet.": "The catalog is not loaded yet. At the first start this takes a moment and needs the internet.",
	"Setnummer oder Name": "Set number or name",
	"Suchen":              "Search",
	"Es gibt weitere Treffer. Suche genauer, am besten mit der Nummer auf der Schachtel.": "There are more results. Search more precisely, best with the number on the box.",
	"Nichts gefunden.":   "Nothing found.",
	"Bild von":           "Picture of",
	"Teileliste":         "Part list",
	"Teile zählen":       "Count parts",
	"Die Teileliste":     "The part list",
	"ist noch nicht da.": "is not here yet.",
	"Speichern":          "Save",
	"Set entfernen":      "Remove set",
	"Das Set wird aus dem Inventar gelöscht. Seine Anleitungen bleiben gespeichert und sind wieder da, wenn du es neu erfasst. Seine Zählung wird gelöscht, und seine Teile verschwinden aus allen Bestellungen, auch wenn sie noch unterwegs sind.": "The set is deleted from the inventory. Its instructions stay and are back when you add it again. Its count is deleted, and its parts disappear from all orders, even if they are still on the way.",
	"Endgültig entfernen": "Remove for good",
	"Erfasst am":          "Added on",
	"Anleitungen":         "Instructions",
	"Die Anleitungen werden gerade bei LEGO gesucht und geladen. Das kann einige Minuten dauern.": "The instructions are being looked up and downloaded from LEGO. This can take some minutes.",
	"Die Anleitungen konnten nicht vollständig geladen werden. Es wird später nochmals versucht.": "The instructions could not be downloaded completely. The app tries again later.",
	"Bei LEGO wurde für dieses Set keine Anleitung gefunden.":                                     "No instructions were found at LEGO for this set.",
	"Keine Anleitung gespeichert.":        "No instructions stored.",
	"Lade einen Scan als PDF hoch.":       "Upload a scan as PDF.",
	"PDF,":                                "PDF,",
	", selbst hochgeladen":                ", uploaded by hand",
	"Die Datei wird vom Server gelöscht.": "The file is deleted from the server.",
	"PDF-Datei":                           "PDF file",
	"PDF hochladen":                       "Upload PDF",
	"Nochmals bei LEGO suchen":            "Search at LEGO again",
	"Nummer, Name, Thema, Notiz":          "Number, name, theme, note",
	"Suche":                               "Search",
	"Überall":                             "Everywhere",
	"Alle Zustände":                       "All conditions",
	"Unvollständig":                       "Incomplete",
	"Ohne Anleitung":                      "No instructions",
	"Vollständig":                         "Complete",
	"Nicht gezählt":                       "Not counted",
	"Keine Anleitung":                     "No instructions",
	"Keine Sets gefunden.":                "No sets found.",

	ownFile: "Own file",

	// Messages
	"Wähle eine Backup-Datei.":                                       "Choose a backup file.",
	"Die Datei ist zu gross. Erlaubt sind 20 GB.":                    "The file is too large. The limit is 20 GB.",
	"Das Backup liess sich nicht einspielen. Details stehen im Log.": "The backup could not be restored. The log has the details.",
	passwordLength: "The password must have " + strconv.Itoa(minPassword) + " to 200 characters.",
	"Die Datei fehlt auf dem Server. Suche sie beim Set nochmals.":                   "The file is missing on the server. Search for it again on the page of the set.",
	"Das Formular ist unvollständig.":                                                "The form is incomplete.",
	"Das Formular ist unvollständig oder zu gross.":                                  "The form is incomplete or too large.",
	"Wähle eine PDF-Datei.":                                                          "Choose a PDF file.",
	"Das ist keine PDF-Datei.":                                                       "This is not a PDF file.",
	"Die Datei ist zu gross. Erlaubt ist 1 GB.":                                      "The file is too large. The limit is 1 GB.",
	"Der Upload wurde unterbrochen.":                                                 "The upload was interrupted.",
	"Der Katalog wird gerade geladen. Versuche es in einer Minute nochmals.":         "The catalog is being loaded. Try again in a minute.",
	"Ungültige Auswahl.":                                                             "Invalid choice.",
	"Für diese Auswahl gibt es nichts zu bestellen.":                                 "There is nothing to order for this selection.",
	"Wähle zuerst Teile aus.":                                                        "Select parts first.",
	"Wähle die CSV-Datei von LEGO.":                                                  "Choose the CSV file from LEGO.",
	"Das ist keine lesbare CSV-Datei.":                                               "This is not a readable CSV file.",
	"Das ist nicht die Datei mit den nicht verfügbaren Teilen von LEGO.":             "This is not the file with unavailable parts from LEGO.",
	"Keines der Teile in der Datei gehört zu dieser Bestellung.":                     "None of the parts in the file belongs to this order.",
	"Es fehlt eine Zahl.":                                                            "A number is missing.",
	"Gib eine Zahl ab 0 ein.":                                                        "Enter a number of 0 or more.",
	"Dafür fehlt dir die Berechtigung.":                                              "You are not allowed to do this.",
	"Das gibt es nicht (mehr).":                                                      "This does not exist (any more).",
	"Diesen Namen gibt es schon.":                                                    "This name is already taken.",
	"Hier sind noch Sets. Wähle, wohin sie umziehen.":                                "There are still sets here. Choose where to move them.",
	"Es muss mindestens ein Admin übrig bleiben.":                                    "At least one admin must remain.",
	"Die Eingabe enthält ungültige Zeichen.":                                         "The input contains invalid characters.",
	"Der Suchtext ist zu lang.":                                                      "The search text is too long.",
	"Der Name muss 1 bis 60 Zeichen lang sein.":                                      "The name must have 1 to 60 characters.",
	"Das Passwort wurde gerade geändert. Melde dich neu an.":                         "The password has just been changed. Sign in again.",
	"Der Einrichtungscode stimmt nicht. Er steht im Log des Containers.":             "The setup code is wrong. It is in the log of the container.",
	"Name oder Passwort ist zu lang.":                                                "Name or password is too long.",
	"Zu viele Anmeldungen gleichzeitig. Versuche es gleich nochmals.":                "Too many sign-ins at the same time. Try again in a moment.",
	"Zu viele Versuche. Warte eine Minute.":                                          "Too many attempts. Wait a minute.",
	"Name oder Passwort stimmt nicht.":                                               "Name or password is wrong.",
	"Das bisherige Passwort stimmt nicht.":                                           "The current password is wrong.",
	"Der Katalog ist weniger als einen Tag alt. Öfter darf er nicht geladen werden.": "The catalog is less than a day old. It must not be loaded more often.",
	"Dein eigenes Passwort änderst du unter «Mein Konto».":                           "Change your own password under “My account”.",
	"Die Notiz darf höchstens 2000 Zeichen lang sein.":                               "The note can have at most 2000 characters.",
	"Diesen Standort gibt es nicht mehr.":                                            "This location does not exist any more.",
	"Da ist etwas schiefgelaufen. Details stehen im Log.":                            "Something went wrong. The log has the details.",
}
