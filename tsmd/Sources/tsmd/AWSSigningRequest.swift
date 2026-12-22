import Foundation
import CryptoKit

enum AWSError: Error, Equatable {
    case invalidRequest(String)
    /// The Secure Enclave refused the key for a reason other than a
    /// cancelled or failed Touch ID. Carries the reason.
    case keyUnusable(String)
    case notApproved
}

/// An IAM Roles Anywhere CreateSession request that the daemon will sign.
/// The daemon checks the request itself, so the role and account in the
/// Touch ID dialog are the ones AWS will act on, not a label from the client.
struct AWSSigningRequest: Equatable, Sendable {
    let stringToSign: String
    let roleARN: String
    let account: String
    let roleName: String
    let durationSeconds: Int

    init(canonicalRequest: String, body: String, amzDate: String, region: String) throws {
        guard Self.matches(amzDate, "[0-9]{8}T[0-9]{6}Z"),
              Self.matches(region, "[a-z]{2}(-[a-z]+)+-[0-9]+") else {
            throw AWSError.invalidRequest("Invalid AWS date or region")
        }
        guard canonicalRequest.hasPrefix("POST\n/sessions\n\n"),
              canonicalRequest.contains("\nhost:rolesanywhere.\(region).amazonaws.com\n"),
              canonicalRequest.hasSuffix("\n" + Self.sha256Hex(body)) else {
            throw AWSError.invalidRequest("Not an IAM Roles Anywhere CreateSession request")
        }
        struct Body: Decodable { let roleArn: String; let durationSeconds: Int }
        guard let parsed = try? JSONDecoder().decode(Body.self, from: Data(body.utf8)),
              Self.matches(parsed.roleArn, "arn:aws:iam::[0-9]{12}:role/[A-Za-z0-9_+=,.@/-]{1,576}"),
              (900...43200).contains(parsed.durationSeconds) else {
            throw AWSError.invalidRequest("Invalid AWS role or session duration")
        }
        roleARN = parsed.roleArn
        account = String(parsed.roleArn.split(separator: ":")[3])
        roleName = (parsed.roleArn as NSString).lastPathComponent
        durationSeconds = parsed.durationSeconds
        stringToSign = [
            "AWS4-X509-ECDSA-SHA256", amzDate,
            "\(amzDate.prefix(8))/\(region)/rolesanywhere/aws4_request",
            Self.sha256Hex(canonicalRequest),
        ].joined(separator: "\n")
    }

    static func sha256Hex(_ s: String) -> String {
        SHA256.hash(data: Data(s.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    private static func matches(_ s: String, _ pattern: String) -> Bool {
        s.range(of: "\\A(?:\(pattern))\\z", options: .regularExpression) != nil
    }
}
