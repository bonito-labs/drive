import Foundation

/// BONITO_APP_DO, for tests: steps separated by commas.
public enum Script: Sendable, Equatable {
    case setup(String)
    case add([String])
    case open, close, quit
    /// Draws the app's own window into a PNG file. This works while the screen is locked.
    case shot(String)
    /// Waits for a file to exist.
    case wait(String)
    case sleep(Double)
    /// Pastes a link into the setup page and presses Join.
    case join(String)
    /// Types the name the setup page asks for when the usual one is taken.
    case ownName(String)
    /// Logs the menu, or clicks the item with this title.
    case menu, click(String)
    /// Runs the JavaScript in a file inside the window's page.
    case js(String)
    /// Quits as a logout does.
    case logout

    public static func parse(_ text: String) -> [Script] {
        var steps: [Script] = []
        for part in text.split(separator: ",") {
            let pieces = part.split(separator: ":", maxSplits: 1).map(String.init)
            let value = pieces.count > 1 ? pieces[1] : ""
            switch pieces[0] {
            case "setup": steps.append(.setup(value))
            case "add":
                // Files added one after the other are one drop.
                if case .add(let paths) = steps.last { steps[steps.count - 1] = .add(paths + [value]) } else { steps.append(.add([value])) }
            case "open": steps.append(.open)
            case "shot": steps.append(.shot(value))
            case "close": steps.append(.close)
            case "quit": steps.append(.quit)
            case "wait": steps.append(.wait(value))
            case "sleep": steps.append(.sleep(Double(value) ?? 0))
            case "join": steps.append(.join(value))
            case "as": steps.append(.ownName(value))
            case "menu": steps.append(.menu)
            case "click": steps.append(.click(value))
            case "js": steps.append(.js(value))
            case "logout": steps.append(.logout)
            default: break
            }
        }
        return steps
    }
}
