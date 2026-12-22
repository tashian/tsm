import XCTest
@testable import tsmd

final class MockAWSSigner: AWSSigner, @unchecked Sendable {
    var reasons: [String] = []
    var shouldFail = false
    func createKey() throws -> AWSKey { AWSKey(blob: Data("blob".utf8), publicKeyDER: Data("pub".utf8)) }
    func sign(_ message: Data, keyBlob: Data, reason: String) async throws -> Data {
        reasons.append(reason)
        if shouldFail { throw VaultError.authFailed }
        return Data([0xAB, 0x01])
    }
}

/// Start times the test can change, to imitate pid reuse.
final class FakeStartTimes: @unchecked Sendable {
    var times: [pid_t: UInt64] = [10: 1000, 20: 2000]
    func of(_ pid: pid_t) -> UInt64 { times[pid] ?? 0 }
}

final class AWSBrokerTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private var signer: MockAWSSigner!
    private var log: MockAccessLog!
    private var starts: FakeStartTimes!
    private var broker: AWSBroker!

    override func setUp() {
        signer = MockAWSSigner()
        log = MockAccessLog()
        starts = FakeStartTimes()
        broker = AWSBroker(signer: signer, accessLog: log, startTime: { [starts] in starts!.of($0) })
    }

    private func start(_ sid: pid_t, enrollment: String = "e1", lasting: TimeInterval = 43200) async throws {
        _ = try await broker.sign(try AWSRequestFixture().parse(), keyBlob: Data(), enrollment: enrollment,
                                  sessionID: sid, peer: PeerInfo(command: "aws s3 ls", secrets: []))
        try await broker.store("creds-\(sid)", expiresAt: now.addingTimeInterval(lasting),
                               enrollment: enrollment, sessionID: sid, now: now)
    }

    private func get(_ sid: pid_t, enrollment: String = "e1", after: TimeInterval = 0) async -> String? {
        await broker.credentials(enrollment: enrollment, sessionID: sid, peer: .unknown,
                                 now: now.addingTimeInterval(after))
    }

    func testDialogNamesRoleAccountDurationAndCommand() async throws {
        try await start(10)
        XCTAssertEqual(signer.reasons,
                       ["start a 12-hour AWS session as 'dev-role' in account 123456789012:\n\naws s3 ls"])
    }

    func testCachedForItsOwnSessionAndEnrollmentOnly() async throws {
        try await start(10)
        var got = await get(10)
        XCTAssertEqual(got, "creds-10")
        got = await get(20)
        XCTAssertNil(got)
        got = await get(10, enrollment: "e2")
        XCTAssertNil(got)
    }

    func testStopsFiveMinutesBeforeExpiry() async throws {
        try await start(10, lasting: 3600)
        var got = await get(10, after: 3299)
        XCTAssertNotNil(got)
        got = await get(10, after: 3301)
        XCTAssertNil(got)
    }

    func testReusedPidDoesNotInheritCredentials() async throws {
        try await start(10)
        starts.times[10] = 5555
        let got = await get(10)
        XCTAssertNil(got)
    }

    func testStoreNeedsAnApprovedSignature() async {
        do {
            try await broker.store("x", expiresAt: now.addingTimeInterval(3600), enrollment: "e1",
                                   sessionID: 10, now: now)
            XCTFail("stored credentials nobody approved")
        } catch {}
    }

    func testCancelledTouchIsLoggedAndApprovesNothing() async throws {
        signer.shouldFail = true
        do { try await start(10); XCTFail("expected failure") } catch {
            XCTAssertEqual(error as? VaultError, .authFailed)
        }
        XCTAssertEqual(log.entries.last?.result, "denied")
        let got = await get(10)
        XCTAssertNil(got)
    }

    func testLockDropsOnlyThatSession() async throws {
        try await start(10)
        try await start(20)
        await broker.lock(sessionID: 10)
        var got = await get(10)
        XCTAssertNil(got)
        got = await get(20)
        XCTAssertNotNil(got)
    }

    func testSweepDropsExpiredAndDeadSessions() async throws {
        try await start(10, lasting: 3600)
        try await start(20)
        await broker.sweep(now: now.addingTimeInterval(3400))
        var active = await broker.hasSessions
        XCTAssertTrue(active)
        starts.times[20] = nil   // the terminal closed
        await broker.sweep(now: now.addingTimeInterval(3400))
        active = await broker.hasSessions
        XCTAssertFalse(active)
    }

    func testReadsAreLogged() async throws {
        try await start(10)
        _ = await get(10)
        XCTAssertEqual(log.entries.map(\.method), ["aws.sign", "aws.credentials"])
        XCTAssertEqual(log.entries.map(\.secret), ["aws:123456789012/dev-role", "aws:123456789012/dev-role"])
    }

    func testStartTimeIsReadableForOtherUsersProcesses() {
        // A terminal tab's session leader is login(1), which runs as root.
        XCTAssertGreaterThan(PeerSession.startTime(of: 1), 0)
        XCTAssertEqual(PeerSession.startTime(of: getpid()), PeerSession.startTime(of: getpid()))
        XCTAssertEqual(PeerSession.startTime(of: 999_999), 0)
    }
}
