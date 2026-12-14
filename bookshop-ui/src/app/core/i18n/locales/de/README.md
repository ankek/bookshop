# German (de) locale

The `common`, `watch`, `opds`, `readstatus`, `audit`, `logs` and `formats`
namespaces in this folder are **machine-drafted** from the matching
`../en/*.json` files (formal "Sie" register). Key sets are identical to `en`,
no key is renamed, and every `{placeholder}` token is preserved verbatim.

**Follow-up: these files need review by a native German speaker before they
are treated as final.**

`metadata`, `app`, `books` and `admin` (task T059) are machine-drafted in
the same way and need the same native-speaker review. This includes the
`metadata.error.<CODE>` keys. Accessible-name strings (`*Aria`, `*.label`) are
written so that they contain the visible button text verbatim.

The three archive catalogs (`archives-form`, `archives-detail`,
`archives-health`, task T036) are machine-drafted and polished against this
glossary; they also need native-speaker review.

The three duplicate-detection catalogs (`duplicates`, `duplicates-copies`,
`duplicates-health`, task T032) are machine-drafted and also need
native-speaker review.

## Terminology decisions

| English | German |
| --- | --- |
| Library | Bibliothek |
| Book | Buch |
| Scan | Scan / Scannen |
| ZIP archive | ZIP-Archiv |
| Archive (generic) | Archiv |
| Unreadable / Skipped / Encrypted (archive entries) | Nicht lesbar / Übersprungen / Verschlüsselt |
| Task | Aufgabe |
| Settings | Einstellungen |
| Audit log | Prüfprotokoll |
| Server log / Logs | Serverprotokoll / Protokolle |
| Read status / Reading status | Lesestatus |
| Watch (folder watching) | Überwachung (Ordnerüberwachung) |
| Polling | Abfrage |
| Purge (permanent delete) | endgültig löschen |
| Revoke | Widerrufen |
| App password | App-Passwort |
| Actor | Akteur |
| Metadata provider (Open Library, Google Books) | Anbieter |
| Provenance: from file / edited / generated / from {provider} | Aus Datei / Bearbeitet / Generiert / Von {provider} |
| Lock / locked / unlocked | sperren / gesperrt / entsperrt |
| Fill gaps | Lücken füllen |
| Overwrite | Überschreiben |
| Proposal | Vorschlag |
| Review (verb / noun) | prüfen / Prüfung |
| Approve / Reject | Genehmigen / Ablehnen |
| Match score / confidence | Übereinstimmung |
| Candidate (lookup result) | Treffer |
| Circuit closed / open | Verbunden / Unterbrochen (column: Verbindung) |
| Bulk edit | Mehrfachbearbeitung |
| Refresh (metadata) | Aktualisierung / aktualisieren |
| Cover | Cover |
| Duplicate (book) / Duplicates | Duplikat / Duplikate |
| Hide / Unhide (copies) | Ausblenden / Einblenden |
| Keeper (kept copy) | Behaltene Kopie |
| Dismissed (group) | Verworfen |
| Confidence (duplicate match) | Sicherheit |
| Shelf | Regal |
| Capability (permission) | Berechtigung |

Kept untranslated: OPDS, EPUB, PDF, CBZ, CBR, CB7, CBX, MOBI, AZW3, FB2, DRM,
URL, HTTPS, `fs.inotify.max_user_watches`, device example "Kobo Libra".
