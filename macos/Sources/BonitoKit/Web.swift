import CryptoKit
import Foundation
import Security

/// Scheme, host and port: what a page may not leave.
public struct Origin: Equatable, Sendable {
    public var scheme: String, host: String, port: Int

    public init?(_ url: URL) {
        guard let scheme = url.scheme?.lowercased(), ["http", "https"].contains(scheme),
              let host = url.host(percentEncoded: false)?.lowercased(), !host.isEmpty else { return nil }
        self.scheme = scheme
        self.host = host.trimmingCharacters(in: CharacterSet(charactersIn: "[]"))
        port = url.port ?? (scheme == "https" ? 443 : 80)
    }
}

/// A one-use link into the console, at the address this Mac reaches the server by.
public struct ConsoleLink: Equatable, Sendable {
    public var url: URL
    /// Set when the server has its own certificate: the only key it may show.
    public var fingerprint: String?

    public init?(printed: String, server: URL) {
        guard let parts = URLComponents(string: printed.trimmingCharacters(in: .whitespacesAndNewlines)),
              ["http", "https"].contains(parts.scheme), parts.path.hasSuffix("/signin"),
              let fragment = parts.fragment, !fragment.isEmpty,
              var own = URLComponents(url: server.appending(path: "signin"), resolvingAgainstBaseURL: false)
        else { return nil }
        let pieces = fragment.split(separator: ".", omittingEmptySubsequences: false)
        if pieces.count == 2 && pieces[1].count == 52 { fingerprint = String(pieces[1]) }
        own.fragment = String(pieces[0])
        guard let url = own.url else { return nil }
        self.url = url
    }
}

public enum Navigation: Equatable, Sendable {
    case allow, download, block
    case openOutside(URL)

    /// Only the server's own pages load in the window. Anything else a person asks for goes to their browser.
    public static func decide(url: URL, origin: Origin, asked: Bool, download: Bool) -> Navigation {
        var subject = url
        if url.scheme == "blob", let inner = URL(string: String(url.absoluteString.dropFirst(5))) { subject = inner }
        if Origin(subject) == origin { return download ? .download : .allow }
        if ["about:blank", "about:srcdoc"].contains(url.absoluteString) { return .allow }
        if asked && ["http", "https", "mailto"].contains(url.scheme?.lowercased()) { return .openOutside(url) }
        return .block
    }
}

/// Only an empty window can retry or close. A loaded page may still be uploading.
public enum FailureAnswer: String, Sendable {
    case tryAgain = "Try Again", close = "Close", ok = "OK"

    @MainActor public static func offer(_ message: String, page: URL?, untrusted: Bool,
                                       present: (Question, @escaping @MainActor (Int) -> Void) -> Void,
                                       retry: @escaping @MainActor (URL) -> Void, close: @escaping @MainActor () -> Void) {
        let choices: [FailureAnswer] = page == nil ? [.ok] : untrusted ? [.close] : [.tryAgain, .close]
        present(Question("Bonito could not open your files", message, choices.map(\.rawValue))) { button in
            guard let page, choices.indices.contains(button) else { return }
            switch choices[button] {
            case .tryAgain: retry(page)
            case .close: close()
            case .ok: break
            }
        }
    }
}

/// A file name that stays in its folder and replaces nothing.
public func downloadName(_ suggested: String, taken: (String) -> Bool) -> String {
    let unsafe = CharacterSet.controlCharacters.union(CharacterSet(charactersIn: "/:\\\u{202A}\u{202B}\u{202C}\u{202D}\u{202E}\u{2066}\u{2067}\u{2068}\u{2069}"))
    var name = String(String.UnicodeScalarView(suggested.unicodeScalars.map { unsafe.contains($0) ? "-" : $0 }))
    name = String(name.drop { $0 == "." || $0 == " " })
    var ext = (name as NSString).pathExtension
    if ext.utf8.count > 20 { ext = "" }
    var stem = ext.isEmpty ? name : (name as NSString).deletingPathExtension
    while stem.utf8.count > 200 { stem.removeLast() }
    if stem.isEmpty { stem = "download" }
    let suffix = ext.isEmpty ? "" : ".\(ext)"
    var candidate = stem + suffix
    var number = 2
    while taken(candidate) {
        candidate = "\(stem) \(number)\(suffix)"
        number += 1
    }
    return candidate
}

public enum Pin {
    /// The same name `bonito` gives a certificate: SHA-256 of its public key info, in base32.
    public static func fingerprint(certificate der: Data) -> String? {
        var certificate = DER(bytes: [UInt8](der)[...])
        guard var body = certificate.next().map({ DER(bytes: $0.content) }),
              var fields = body.next().map({ DER(bytes: $0.content) }),
              var field = fields.next() else { return nil }
        if field.tag == 0xA0 { guard let serial = fields.next() else { return nil }; field = serial }
        // After the serial: algorithm, issuer, validity, subject, then the key.
        for _ in 0..<5 {
            guard let next = fields.next() else { return nil }
            field = next
        }
        let alphabet = Array("abcdefghijklmnopqrstuvwxyz234567")
        var out = "", bits = 0, value = 0
        for byte in SHA256.hash(data: field.whole) {
            value = (value << 8 | Int(byte)) & 0xFFF
            bits += 8
            while bits >= 5 {
                bits -= 5
                out.append(alphabet[value >> bits & 31])
            }
        }
        if bits > 0 { out.append(alphabet[value << (5 - bits) & 31]) }
        return out
    }

    /// Accepts the pinned key for this origin and nothing else; all other trust stays with the system.
    public static func answer(_ challenge: URLAuthenticationChallenge, origin: Origin, fingerprint: String?) -> (URLSession.AuthChallengeDisposition, URLCredential?) {
        let space = challenge.protectionSpace
        guard let fingerprint, space.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              space.host.lowercased() == origin.host, space.port == origin.port,
              let trust = space.serverTrust else { return (.performDefaultHandling, nil) }
        guard let leaf = (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first,
              self.fingerprint(certificate: SecCertificateCopyData(leaf) as Data) == fingerprint.lowercased()
        else { return (.cancelAuthenticationChallenge, nil) }
        return (.useCredential, URLCredential(trust: trust))
    }
}

private struct DER {
    var bytes: ArraySlice<UInt8>

    mutating func next() -> (tag: UInt8, content: ArraySlice<UInt8>, whole: ArraySlice<UInt8>)? {
        var i = bytes.startIndex
        guard bytes.count >= 2 else { return nil }
        let tag = bytes[i]
        var length = Int(bytes[i + 1])
        i += 2
        if length > 127 {
            let count = length - 128
            guard (1...4).contains(count), bytes.endIndex - i >= count else { return nil }
            length = bytes[i..<i + count].reduce(0) { $0 << 8 | Int($1) }
            i += count
        }
        guard bytes.endIndex - i >= length else { return nil }
        let whole = bytes[bytes.startIndex..<i + length]
        bytes = bytes[(i + length)...]
        return (tag, whole.suffix(length), whole)
    }
}

/// What the window's page posts: {"uploads": N} while it uploads, {"drag": true} and {"zoom": true} for presses where a title bar would be,
/// {"reviewed": {"drive": D, "moved_id": M, "id": I, "moved_rev": N, "rev": N}} when the person keeps both files of a separate save.
/// For a missing file the page sends the drive revision from before the final file check.
public enum PageMessage: Equatable, Sendable {
    case uploads(Int), drag, zoom
    case reviewed(Review)

    public struct Review: Equatable, Sendable {
        let drive: String
        let movedID: String
        let id: String
        let movedRev: Int
        let rev: Int
    }

    /// Nil when it is not to be believed.
    public init?(_ body: Any, mainFrame: Bool, from: (scheme: String, host: String, port: Int), origin: Origin) {
        let port = from.port != 0 ? from.port : from.scheme == "https" ? 443 : 80
        guard mainFrame, from.scheme.lowercased() == origin.scheme,
              from.host.lowercased().trimmingCharacters(in: CharacterSet(charactersIn: "[]")) == origin.host, port == origin.port,
              let body = body as? [String: Any], body.count == 1, let (name, any) = body.first else { return nil }
        if name == "reviewed" {
            guard let pair = any as? [String: Any], pair.count == 5,
                  let drive = pair["drive"] as? String, let movedID = pair["moved_id"] as? String, let id = pair["id"] as? String,
                  movedID != id, let movedRev = Self.revision(pair["moved_rev"]), let rev = Self.revision(pair["rev"]) else { return nil }
            self = .reviewed(Review(drive: drive, movedID: movedID, id: id, movedRev: movedRev, rev: rev))
            return
        }
        guard let value = any as? NSNumber else { return nil }
        let bool = CFGetTypeID(value) == CFBooleanGetTypeID()
        switch name {
        case "uploads" where !bool && value.doubleValue == value.doubleValue.rounded() && (0...1_000_000).contains(value.doubleValue):
            self = .uploads(value.intValue)
        case "drag" where bool && value.boolValue: self = .drag
        case "zoom" where bool && value.boolValue: self = .zoom
        default: return nil
        }
    }

    private static func revision(_ any: Any?) -> Int? {
        guard let value = any as? NSNumber, CFGetTypeID(value) != CFBooleanGetTypeID(),
              let rev = Int(exactly: value.doubleValue), (0...9_007_199_254_740_991).contains(rev) else { return nil }
        return rev
    }
}
