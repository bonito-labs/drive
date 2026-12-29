import Foundation
import Testing
@testable import BonitoKit

@Suite struct MacHandoffTests {
    static func status(_ pairs: [[String: Any]]?, conflicts: [String] = []) throws -> AppStatus {
        var state: [String: Any] = ["state": "connected", "conflicts": conflicts]
        state["reused"] = pairs
        let json: [String: Any] = [
            "version": "1",
            "servers": [["name": "studio", "url": "https://studio.invalid", "local": false, "drives": [["id": "d_print", "name": "Print"]]]],
            "mounts": [["server": "studio", "drive": "Print", "drive_id": "d_print", "folder": "/print", "on": true, "status": state]],
        ]
        return try JSONDecoder().decode(AppStatus.self, from: JSONSerialization.data(withJSONObject: json))
    }

    static var contract: [String: Any] { ["path": "order.txt", "moved": "print-order.txt", "id": "f_new", "rev": 9, "moved_id": "f_original", "moved_rev": 8] }

    private func shown(_ status: AppStatus) -> Shown { Shown.of(status, Activity(), saving: Unsent.of(status)) }

    @Test func contractExampleOpensTheSameTwoFilesAsTheBrowser() throws {
        let needs = shown(try Self.status([Self.contract])).needs
        try #require(needs.count == 1)
        #expect(needs[0].text == "order.txt and print-order.txt were saved separately")
        guard case .separate(let drive, let path) = needs[0].page else {
            Issue.record("Expected a separate save")
            return
        }
        #expect(drive.id == "d_print")
        #expect(path == "separate/f_original/f_new")
    }

    @Test(arguments: [nil, "id", "moved_id"] as [String?])
    func withoutBothIDsTheDialogNamesBothPaths(missing: String?) throws {
        var pair = Self.contract
        if let missing { pair[missing] = nil } else { (pair["id"], pair["moved_id"]) = (nil, nil) }
        let needs = shown(try Self.status([pair])).needs
        try #require(needs.count == 1)
        guard case .message(let detail) = needs[0].page else {
            Issue.record("no dialog without both IDs")
            return
        }
        #expect(detail.contains("order.txt") && detail.contains("print-order.txt"))
    }

    @Test(arguments: ["../x", "a/b", "f?x", "f#1", "", "é", "f_new", String(repeating: "z", count: 129)])
    func anIDThatCouldChangeTheRouteIsNotUsed(id: String) throws {
        var pair = Self.contract
        pair["moved_id"] = id
        let needs = shown(try Self.status([pair])).needs
        try #require(needs.count == 1)
        guard case .message = needs[0].page else {
            Issue.record("\(id) reached the address")
            return
        }
    }

    @Test func onePairOneAlert() throws {
        let needs = shown(try Self.status([Self.contract, Self.contract])).needs
        #expect(needs.count == 1)
        var telling = Telling()
        let start = Date(timeIntervalSince1970: 0)
        telling.heard(needs, now: start)
        #expect(telling.due(now: start + 5)?.count == 1)
        telling.heard(needs, now: start + 6)
        #expect(telling.due(now: start + 20) == nil)
    }

    @Test func aConflictCopyKeepsItsOwnRouteAndGetsNoSecondAlert() throws {
        let copy = "order (conflict Ada 2026-12-27).txt"
        let pair: [String: Any] = ["path": "order.txt", "moved": copy, "id": "f_new", "moved_id": "f_original"]
        let needs = shown(try Self.status([pair], conflicts: [copy])).needs
        try #require(needs.count == 1)
        #expect(needs[0].text == "order.txt has a second version")
        let drive = try #require(DriveRef.all(try Self.status([pair])).first)
        #expect(needs[0].page == .console("needs", drive))
    }

    @Test func aTemplateCopyIsQuiet() throws {
        #expect(shown(try Self.status(nil)) == Shown(icon: .normal, line: "Everything is saved"))
    }

    @Test(arguments: ["Notes #3.md", "Plan%20A.md", "Final?.pdf", "Résumé 100% \"done\".txt"])
    func specialNamesStayWholeAndOutOfTheRoute(name: String) throws {
        var pair = Self.contract
        pair["path"] = "folder/\(name)"
        let needs = shown(try Self.status([pair])).needs
        try #require(needs.count == 1)
        #expect(needs[0].text == "\(name) and print-order.txt were saved separately")
        let drive = try #require(DriveRef.all(try Self.status([pair])).first)
        #expect(needs[0].page == .separate(drive, path: "separate/f_original/f_new"))
    }
}
