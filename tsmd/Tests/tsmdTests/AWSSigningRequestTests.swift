import XCTest
import CryptoKit
@testable import tsmd

/// A well-formed CreateSession request, as the CLI builds it.
struct AWSRequestFixture {
    var region = "us-west-2"
    var date = "20261222T120000Z"
    var role = "arn:aws:iam::123456789012:role/tsm/dev-role"
    var seconds = 43200
    var host: String?
    var firstLines = "POST\n/sessions\n\n"
    var bodyHash: String?

    var body: String { #"{"durationSeconds":\#(seconds),"roleArn":"\#(role)"}"# }
    var canonical: String {
        firstLines + "content-type:application/json\nhost:\(host ?? "rolesanywhere.\(region).amazonaws.com")\n"
            + "x-amz-date:\(date)\nx-amz-x509:QUJD\n\ncontent-type;host;x-amz-date;x-amz-x509\n"
            + (bodyHash ?? AWSSigningRequest.sha256Hex(body))
    }
    func parse() throws -> AWSSigningRequest {
        try AWSSigningRequest(canonicalRequest: canonical, body: body, amzDate: date, region: region)
    }
}

final class AWSSigningRequestTests: XCTestCase {
    func testStringToSign() throws {
        let f = AWSRequestFixture()
        let r = try f.parse()
        XCTAssertEqual(r.stringToSign, """
            AWS4-X509-ECDSA-SHA256
            20261222T120000Z
            20261222/us-west-2/rolesanywhere/aws4_request
            \(AWSSigningRequest.sha256Hex(f.canonical))
            """)
        XCTAssertEqual(r.roleARN, f.role)
        XCTAssertEqual(r.account, "123456789012")
        XCTAssertEqual(r.roleName, "dev-role")
        XCTAssertEqual(r.durationSeconds, 43200)
    }

    func testRejectsBodyThatIsNotTheOneSigned() {
        // The dialog shows the role from the body, so the hash must cover it.
        XCTAssertThrowsError(try AWSRequestFixture(bodyHash: String(repeating: "0", count: 64)).parse())
    }

    func testRejectsOtherRequestsAndHosts() {
        XCTAssertThrowsError(try AWSRequestFixture(firstLines: "GET\n/profiles\n\n").parse())
        XCTAssertThrowsError(try AWSRequestFixture(host: "evil.example.com").parse())
    }

    func testRejectsMalformedFields() {
        XCTAssertThrowsError(try AWSRequestFixture(region: "us-west-2/x").parse())
        XCTAssertThrowsError(try AWSRequestFixture(region: "us-west-2\n").parse())
        XCTAssertThrowsError(try AWSRequestFixture(date: "2026-12-22").parse())
        XCTAssertThrowsError(try AWSRequestFixture(role: "arn:aws:iam::1:role/x y").parse())
        XCTAssertThrowsError(try AWSRequestFixture(seconds: 60).parse())
        XCTAssertThrowsError(try AWSRequestFixture(seconds: 90000).parse())
    }
}
