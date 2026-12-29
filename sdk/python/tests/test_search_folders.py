"""Find the same revisions in the SDK and CLI after files change folders."""

import json

from cli_support import CliCase
from support import QUICK

# Each language has six documents. The queries match a+b, b, c+d, d, e, f,
# then two missing words. Keep natural sentences, including unspaced Japanese.
COLLECTIONS = [
    ("ja", "予約 会員 絵本 中庭 書庫 夜間 雑誌 地図", (
        "新刊の予約は金曜からです。", "予約には会員証が必要です。",
        "絵本を読む会を開きます。", "絵本の会は中庭で行います。",
        "書庫の工事は三月に終了しました。", "夜間は正面の返却口をご利用ください。",
    )),
    ("es", "estación ascensor tranvía puente helada lago ferry huelga", (
        "El autobús escolar para en la estación de Pinar.", "La estación central tendrá ascensor en junio.",
        "El tranvía nocturno circula los sábados.", "El puente cierra por obras y el tranvía cambia de ruta.",
        "La helada obligó a suspender los viajes del lunes.", "Los domingos habrá un autobús extra al lago.",
    )),
    ("de", "Drehbank Riemen Prüfung Halle Kompressor Bohrer Lack Säge", (
        "Die Drehbank vor Arbeitsbeginn ölen.", "Die Drehbank braucht einen neuen Riemen.",
        "Die Prüfung der Fräse ist abgeschlossen.", "Für die Prüfung am Freitag ist die Halle gesperrt.",
        "Der Kompressor wurde im April verkauft.", "Zwei Bohrer fehlen im Schrank.",
    )),
    ("el", "πρόβα αυλή κοστούμια ταξί πρεμιέρα εισιτήρια χορός σκηνικά", (
        "Η πρόβα αρχίζει στις οκτώ.", "Η πρόβα της Τρίτης θα γίνει στην αυλή.",
        "Τα κοστούμια χρειάζονται καθάρισμα.", "Τα κοστούμια θα πάνε με ταξί στο θέατρο.",
        "Η πρεμιέρα έγινε τον Μάιο.", "Τα εισιτήρια διατίθενται από αύριο.",
    )),
    ("en", "mirror mount comet fog dome lunar eclipse meteor", (
        "The telescope mirror needs cleaning before dusk.", "A new mirror arrives with the mount on Tuesday.",
        "Track the comet just after midnight.", "The comet session moves to Friday due to fog.",
        "Ice sealed the dome in February.", "Families may book a lunar tour online.",
    )),
    ("fr", "levain terrasse framboises camion pétrin brioches noisettes farine", (
        "Le levain repose au frais toute la nuit.", "Préparer le pain au levain pour la terrasse.",
        "Garnir les tartes de framboises avant midi.", "Les framboises arrivent par camion lundi.",
        "Le pétrin a été remplacé en mars.", "Réserver deux brioches pour le goûter.",
    )),
    ("it", "restauro tecnici scuole cortile mosaico residenti bronzo audioguida", (
        "Il restauro della cornice termina a maggio.", "Il restauro richiede due tecnici.",
        "Visite per le scuole ogni sabato.", "Le scuole entrano dal cortile durante i lavori.",
        "Il mosaico è tornato a Roma a marzo.", "Ingresso gratuito per i residenti.",
    )),
    ("nl", "kas dak peren manden vorst pomp tomaten mest", (
        "De sla groeit in de kas naast de poort.", "Het dak van de kas lekt bij regen.",
        "De peren zijn rijp in augustus.", "Lever de peren in manden aan de markt.",
        "De vorst beschadigde drie bomen.", "Gebruik de pomp bij de vijver.",
    )),
    ("pl", "peron windę kurs burzy Mróz Ulga rower wagon", (
        "Pociąg na północ obsługuje peron drugi.", "Nowy peron ma windę przy wejściu.",
        "W sobotę rusza dodatkowy kurs do portu.", "Nocny kurs odwołano z powodu burzy.",
        "Mróz uszkodził przewody w styczniu.", "Ulga szkolna wymaga legitymacji.",
    )),
    ("pt", "maré farol algas laboratório erosão enseada corais tubarão", (
        "A maré baixa expôs bancos de areia.", "A maré subiu dois metros junto ao farol.",
        "Recolher algas junto às rochas.", "As algas seguem para o laboratório em caixas frias.",
        "A erosão recuou no setor norte.", "Evitar a enseada durante a tarde.",
    )),
    ("sv", "färjan Dimma cyklar porten Isen Barn hundar kafé", (
        "Första färjan går från hamnen klockan sex.", "Dimma försenar färjan till ön.",
        "Alla cyklar står på nedre däck.", "Ta ombord cyklar genom den bakre porten.",
        "Isen stoppade trafiken i januari.", "Barn reser gratis på söndagar.",
    )),
    ("tr", "elma lira Peynir kamyon kiraz Ekmek balık üzüm", (
        "Taze elma kasaları saat sekizde geldi.", "Bugün bir kilo elma otuz lira.",
        "Peynir için soğuk dolap ayrıldı.", "Peynir taşıyan kamyon kuzey kapısında bekliyor.",
        "Dolu yüzünden kiraz hasadı azaldı.", "Ekmek kalmadı ve fırın kapandı.",
    )),
]


class SearchFolders(CliCase):
    def test_search_after_moves(self) -> None:
        for language, terms, texts in (COLLECTIONS[:2] if QUICK else COLLECTIONS):
            entries = {
                name: self.drive.write(f"{language}/Inbox/{name}.txt", text + "\n").entry
                for name, text in zip("abcdef", texts, strict=True)
            }
            for name, folder in (("d", "Filed"), ("e", "Archive")):
                old = entries[name]
                entries[name] = self.drive.move(old, f"{language}/{folder}/{name}.txt").entry
                self.assertEqual(entries[name].id, old.id)

            def check(folder: str, query: str, names: str) -> None:
                with self.subTest(folder=folder, query=query):
                    expected = [(entries[n].id, entries[n].path, entries[n].rev) for n in names]
                    page = self.drive.search(query, folder=folder)
                    self.assertEqual((page.complete, page.more, page.unread, page.total),
                                     (True, False, 0, len(expected)))
                    hits = [(h.id, h.path, h.rev) for h in page.hits]
                    self.assertCountEqual(hits, expected)
                    result = self.command("search", "--json", "--in", folder, query, code=0 if names else 1)
                    self.assertEqual(result.stderr, b"")
                    rows = map(json.loads, result.stdout.splitlines())
                    self.assertEqual([(r["id"], r["path"], r["rev"]) for r in rows], hits)

            queries = terms.split()
            for query, names in zip(queries, ("ab", "b", "cd", "d", "e", "f", "", ""), strict=True):
                check(language, query, names)
            check(f"{language}/Inbox", queries[2], "c")
            check(f"{language}/Filed", queries[2], "d")
            check(f"{language}/Inbox", queries[4], "")
            check(f"{language}/Archive", queries[4], "e")
