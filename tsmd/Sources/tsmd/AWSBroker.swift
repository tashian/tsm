import Foundation

/// Holds AWS sessions in memory, one per terminal or agent session. Separate
/// from the vault: the vault TTL, screen lock, and sleep do not end an AWS
/// session. `tsm lock`, AWS's own expiration, and daemon exit do.
actor AWSBroker {
    /// Session ids are pids, and an AWS session can outlive its terminal by
    /// hours. The leader's start time keeps a reused pid from matching.
    private struct Key: Hashable {
        let sessionID: pid_t
        let startTime: UInt64
        let enrollment: String
    }

    private struct Entry {
        let credentials: String
        let expiresAt: Date
        let label: String
    }

    /// Stop using credentials this long before AWS does.
    static let margin: TimeInterval = 300
    private static let maxLifetime: TimeInterval = 43200 + 120

    private let signer: AWSSigner
    private let accessLog: AccessLogProvider
    private let startTime: @Sendable (pid_t) -> UInt64
    private var entries: [Key: Entry] = [:]
    /// Signatures the user approved, waiting for the credentials they bought.
    private var approved: [Key: String] = [:]

    init(signer: AWSSigner = SecureEnclaveSigner(), accessLog: AccessLogProvider = FileAccessLog(),
         startTime: @escaping @Sendable (pid_t) -> UInt64 = { PeerSession.startTime(of: $0) }) {
        self.signer = signer
        self.accessLog = accessLog
        self.startTime = startTime
    }

    var hasSessions: Bool { !entries.isEmpty }

    func createKey() throws -> AWSKey { try signer.createKey() }

    func sign(_ request: AWSSigningRequest, keyBlob: Data, enrollment: String,
              sessionID: pid_t, peer: PeerInfo) async throws -> Data {
        let key = makeKey(sessionID, enrollment)
        let label = "aws:\(request.account)/\(request.roleName)"
        do {
            let signature = try await signer.sign(
                Data(request.stringToSign.utf8), keyBlob: keyBlob,
                reason: DialogReason.aws(request, command: peer.command))
            approved[key] = label
            try? accessLog.log(method: "aws.sign", secret: label, command: peer.command, result: "ok")
            return signature
        } catch {
            try? accessLog.log(method: "aws.sign", secret: label, command: peer.command, result: "denied")
            throw error
        }
    }

    func store(_ credentials: String, expiresAt: Date, enrollment: String,
               sessionID: pid_t, now: Date = Date()) throws {
        let key = makeKey(sessionID, enrollment)
        guard let label = approved.removeValue(forKey: key) else { throw AWSError.notApproved }
        entries[key] = Entry(credentials: credentials,
                             expiresAt: min(expiresAt, now.addingTimeInterval(Self.maxLifetime)),
                             label: label)
    }

    func credentials(enrollment: String, sessionID: pid_t, peer: PeerInfo, now: Date = Date()) -> String? {
        guard let entry = live(enrollment, sessionID, now) else { return nil }
        try? accessLog.log(method: "aws.credentials", secret: entry.label, command: peer.command, result: "ok")
        return entry.credentials
    }

    func expiration(enrollment: String, sessionID: pid_t, now: Date = Date()) -> Date? {
        live(enrollment, sessionID, now)?.expiresAt
    }

    func lock(sessionID: pid_t) {
        entries = entries.filter { $0.key.sessionID != sessionID }
        approved = approved.filter { $0.key.sessionID != sessionID }
    }

    func lockAll() {
        entries.removeAll()
        approved.removeAll()
    }

    /// Drops sessions that expired or whose terminal closed.
    func sweep(now: Date = Date()) {
        entries = entries.filter { isUsable($0.value, now) && startTime($0.key.sessionID) == $0.key.startTime }
        approved = approved.filter { startTime($0.key.sessionID) == $0.key.startTime }
    }

    private func makeKey(_ sessionID: pid_t, _ enrollment: String) -> Key {
        Key(sessionID: sessionID, startTime: startTime(sessionID), enrollment: enrollment)
    }

    private func isUsable(_ entry: Entry, _ now: Date) -> Bool {
        entry.expiresAt.timeIntervalSince(now) > Self.margin
    }

    private func live(_ enrollment: String, _ sessionID: pid_t, _ now: Date) -> Entry? {
        guard let entry = entries[makeKey(sessionID, enrollment)], isUsable(entry, now) else { return nil }
        return entry
    }
}
