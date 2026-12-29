import Foundation

public enum JoinLink {
    public struct Invalid: LocalizedError, Equatable {
        public var errorDescription: String?
    }

    /// The pasted text as an invite link, or a sentence that says what is wrong with it.
    public static func check(_ pasted: String) throws -> String {
        func refuse(_ why: String) -> Invalid { Invalid(errorDescription: why) }
        let invalid = refuse("That is not an invite link. Copy the whole link, starting with https.")
        let input = pasted.trimmingCharacters(in: .whitespacesAndNewlines)
        let command = "bonito join "
        let text: String
        if input.hasPrefix(command) {
            // Accept the one argument printed by bonito invite, without interpreting shell syntax.
            var argument = input.dropFirst(command.count)
            if let quote = argument.first, quote == "'" || quote == "\"" {
                guard argument.count >= 2, argument.last == quote else { throw invalid }
                argument = argument.dropFirst().dropLast()
            }
            let operators = CharacterSet(charactersIn: "'\"<>;|&$()`\\").union(.controlCharacters)
            text = String(argument)
            guard text.rangeOfCharacter(from: operators) == nil else { throw invalid }
        } else {
            text = input.trimmingCharacters(in: CharacterSet.whitespacesAndNewlines.union(CharacterSet(charactersIn: "'\"<>")))
        }
        if text.isEmpty { throw refuse("Paste an invite link first.") }
        guard !text.contains(where: \.isWhitespace), let parts = URLComponents(string: text),
              ["http", "https"].contains(parts.scheme?.lowercased()), !(parts.host ?? "").isEmpty,
              parts.user == nil, parts.password == nil
        else { throw invalid }
        // A server behind a proxy may live under a folder of its own.
        if !["join", "signin"].contains(parts.path.split(separator: "/").last) {
            throw refuse("That link is not an invite. Ask for an invite link.")
        }
        if (parts.fragment ?? "").isEmpty { throw refuse("That link is cut off. Copy the whole link again.") }
        return text
    }
}
