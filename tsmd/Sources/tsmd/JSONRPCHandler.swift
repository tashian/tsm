import Foundation

actor JSONRPCHandler {
    let vault: Vault
    let idleTracker: IdleTracker

    init(vault: Vault, idleTracker: IdleTracker = IdleTracker()) {
        self.vault = vault
        self.idleTracker = idleTracker
    }

    func handle(_ request: JSONRPCRequest, sessionID: pid_t,
                peer: PeerInfo = .unknown, approvals: ApprovalSet = ApprovalSet()) async -> JSONRPCResponse {
        await idleTracker.bump()
        do {
            let result = try await dispatch(request, sessionID: sessionID, peer: peer, approvals: approvals)
            return JSONRPCResponse(result: result, id: request.id)
        } catch let error as VaultError {
            return JSONRPCResponse(error: mapVaultError(error), id: request.id)
        } catch let error as CryptoError {
            return JSONRPCResponse(
                error: JSONRPCError(code: RPCErrorCode.internalError, message: "\(error)"),
                id: request.id
            )
        } catch {
            return JSONRPCResponse(
                error: JSONRPCError(code: RPCErrorCode.internalError, message: error.localizedDescription),
                id: request.id
            )
        }
    }

    private func dispatch(_ req: JSONRPCRequest, sessionID: pid_t,
                          peer: PeerInfo, approvals: ApprovalSet) async throws -> JSONValue {
        switch req.method {
        case "vault.init":
            let passphrase = req.stringParam("recovery_passphrase")
            try await vault.initialize(recoveryPassphrase: passphrase, sessionID: sessionID)
            return .object(["ok": .bool(true)])

        case "vault.unlock":
            let passphrase = req.stringParam("passphrase")
            try await vault.unlock(passphrase: passphrase, sessionID: sessionID, peer: peer, approvals: approvals)
            let status = await vault.status(sessionID: sessionID)
            var resp: [String: JSONValue] = ["ok": .bool(true)]
            if let ttl = status.ttlRemainingSeconds {
                resp["ttl_remaining_seconds"] = .int(ttl)
            }
            return .object(resp)

        case "vault.lock":
            await vault.lock(sessionID: sessionID)
            return .object(["ok": .bool(true)])

        case "vault.status":
            let status = await vault.status(sessionID: sessionID)
            return encodeToJSONValue(status)

        case "vault.list":
            let secrets = try await vault.list(sessionID: sessionID)
            return encodeToJSONValue(secrets)

        case "vault.get":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            let secret = try await vault.get(name: name, sessionID: sessionID, peer: peer, approvals: approvals)
            return .object(["name": .string(secret.name), "value": .string(secret.value)])

        case "vault.add":
            guard let name = req.stringParam("name"),
                  let value = req.stringParam("value") else {
                throw VaultError.invalidName("Missing 'name' or 'value' parameter")
            }
            let displayName = req.stringParam("display_name") ?? ""
            let description = req.stringParam("description") ?? ""
            let confirm = req.param("confirm")?.boolValue ?? false
            let tags: [String] = {
                if case .array(let arr) = req.param("tags") {
                    return arr.compactMap { $0.stringValue }
                }
                return []
            }()
            try await vault.add(name: name, displayName: displayName, value: value,
                               description: description, confirm: confirm, tags: tags,
                               sessionID: sessionID, peer: peer)
            return .object(["ok": .bool(true)])

        case "vault.remove":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            try await vault.remove(name: name, sessionID: sessionID, peer: peer)
            return .object(["ok": .bool(true)])

        case "vault.edit":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            try await vault.edit(
                name: name,
                displayName: req.stringParam("display_name"),
                value: req.stringParam("value"),
                description: req.stringParam("description"),
                confirm: req.param("confirm")?.boolValue,
                tags: {
                    if case .array(let arr) = req.param("tags") {
                        return arr.compactMap { $0.stringValue }
                    }
                    return nil
                }(),
                sessionID: sessionID,
                peer: peer
            )
            return .object(["ok": .bool(true)])

        case "vault.config.get":
            let cfg = try await vault.getConfig(sessionID: sessionID)
            return configJSON(cfg)

        case "vault.config.set":
            let ttlParam = req.param("ttl_seconds")
            let lockParam = req.param("lock_on_away")
            guard ttlParam != nil || lockParam != nil else {
                throw VaultError.invalidConfig("Missing 'ttl_seconds' or 'lock_on_away' parameter")
            }
            if ttlParam != nil && ttlParam?.intValue == nil {
                throw VaultError.invalidConfig("'ttl_seconds' must be an integer")
            }
            if lockParam != nil && lockParam?.boolValue == nil {
                throw VaultError.invalidConfig("'lock_on_away' must be a boolean")
            }
            let cfg = try await vault.setConfig(ttlSeconds: ttlParam?.intValue,
                                                lockOnAway: lockParam?.boolValue,
                                                sessionID: sessionID)
            return configJSON(cfg)

        case "vault.reset":
            // sessionID intentionally omitted: reset is gated by Touch ID
            // alone and must remain reachable while the vault is locked, so
            // a user with a forgotten passphrase can recover.
            try await vault.reset(peer: peer)
            return .object(["ok": .bool(true)])

        case "auth.can_confirm":
            return .object(["can_confirm": .bool(await vault.canConfirm())])

        case "daemon.capabilities":
            let caps = await vault.capabilities()
            return encodeToJSONValue(caps)

        case "daemon.shutdown":
            return .object(["ok": .bool(true)])

        default:
            throw JSONRPCHandlerError.methodNotFound(req.method)
        }
    }

    private func mapVaultError(_ error: VaultError) -> JSONRPCError {
        switch error {
        case .locked:
            return JSONRPCError(
                code: RPCErrorCode.vaultLocked,
                message: "Vault is locked",
                data: ["auth_method": .string("touchid")]
            )
        case .authRequired, .authFailed:
            return JSONRPCError(
                code: RPCErrorCode.authRequired,
                message: "Authentication required",
                data: ["auth_method": .string("touchid")]
            )
        case .authUnavailable(let reason):
            return JSONRPCError(
                code: RPCErrorCode.authUnavailable,
                message: reason,
                data: ["auth_method": .string("touchid")]
            )
        case .secretNotFound(let name):
            return JSONRPCError(
                code: RPCErrorCode.secretNotFound,
                message: "Secret not found: \(name)"
            )
        case .notInitialized:
            return JSONRPCError(
                code: RPCErrorCode.vaultLocked,
                message: "Vault not initialized. Run 'tsm init'."
            )
        case .alreadyInitialized:
            return JSONRPCError(
                code: RPCErrorCode.internalError,
                message: "Vault already initialized"
            )
        case .secretAlreadyExists(let name):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: "Secret already exists: \(name)"
            )
        case .invalidName(let msg):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: msg
            )
        case .invalidConfig(let msg):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: msg
            )
        }
    }

    private func configJSON(_ cfg: VaultConfig) -> JSONValue {
        .object(["ttl_seconds": .int(cfg.ttlSeconds), "lock_on_away": .bool(cfg.lockOnAway)])
    }

    private func encodeToJSONValue<T: Encodable>(_ value: T) -> JSONValue {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        guard let data = try? encoder.encode(value),
              let jsonValue = try? JSONDecoder().decode(JSONValue.self, from: data) else {
            return .null
        }
        return jsonValue
    }
}

enum JSONRPCHandlerError: Error {
    case methodNotFound(String)
}
