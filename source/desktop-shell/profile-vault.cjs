"use strict";

const { createCipheriv, createHmac, randomBytes, timingSafeEqual } = require("node:crypto");
const { constants, promises: fs } = require("node:fs");
const path = require("node:path");

const keyRoute = "/api/profile-vault/key";
const responseDomain = "player-sync/vault/local/response/v1\n";
const requestDomain = "player-sync/vault/local/request/v1\n";
const encryptedKeyLimit = 4096;

function digest(token, text) {
  return createHmac("sha256", token).update(text).digest();
}

function verifyState(state, token, context) {
  if (typeof state?.enabled !== "boolean" || typeof state.needsKey !== "boolean" ||
      typeof state.proof !== "string" || !/^[0-9a-f]{64}$/.test(state.proof)) return false;
  const expected = digest(token, responseDomain + context + "\n" +
    Number(state.enabled) + "\n" + Number(state.needsKey));
  return timingSafeEqual(expected, Buffer.from(state.proof, "hex"));
}

function sealProvision(token, context, message) {
  const secret = digest(token, requestDomain + context);
  const iv = randomBytes(12);
  try {
    const cipher = createCipheriv("aes-256-gcm", secret, iv);
    const ciphertext = Buffer.concat([cipher.update(JSON.stringify(message), "utf8"), cipher.final()]);
    return JSON.stringify({ sealed: Buffer.concat([iv, ciphertext, cipher.getAuthTag()]).toString("base64url") });
  } finally {
    secret.fill(0);
  }
}

// Electron 45's Linux POSIX fallback produces v10 even when the async API
// reports encryption available. Only KWallet/Secret Service and Secret Portal
// blobs are allowed. On Windows v10 denotes a DPAPI-protected provider.
function protectedCiphertext(bytes, platform) {
  if (!Buffer.isBuffer(bytes) || bytes.length <= 3 || bytes.length > encryptedKeyLimit) return false;
  const tag = bytes.toString("ascii", 0, 3);
  return platform === "win32" ? tag === "v10" :
    platform === "linux" && (tag === "v11" || tag === "v12");
}

async function readEncryptedKey(file, platform) {
  const before = await fs.lstat(file);
  if (!before.isFile() || before.size > encryptedKeyLimit ||
      (platform !== "win32" && (before.mode & 0o077))) throw new Error("Invalid profile key file.");
  const handle = await fs.open(file, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
  try {
    const info = await handle.stat();
    if (!info.isFile() || before.dev !== info.dev || before.ino !== info.ino ||
        before.size !== info.size || before.mode !== info.mode) throw new Error("Profile key file changed.");
    const storage = Buffer.alloc(encryptedKeyLimit + 1);
    const { bytesRead } = await handle.read(storage);
    const bytes = storage.subarray(0, bytesRead);
    if (bytesRead !== info.size || !protectedCiphertext(bytes, platform)) throw new Error("Invalid protected profile key.");
    return bytes;
  } finally {
    await handle.close();
  }
}

async function writeEncryptedKey(file, ciphertext, platform, replace = false) {
  const directory = path.dirname(file);
  await fs.mkdir(directory, { recursive: true, mode: 0o700 });
  const temporary = file + "." + randomBytes(16).toString("hex") + ".tmp";
  const handle = await fs.open(temporary, "wx", 0o600);
  try {
    try {
      await handle.writeFile(ciphertext);
      await handle.sync();
    } finally {
      await handle.close();
    }
    // A new installation may race. The first published key stays authoritative.
    if (replace) await fs.rename(temporary, file);
    else await fs.link(temporary, file);
    if (platform !== "win32") {
      const folder = await fs.open(directory, "r");
      try {
        await folder.sync();
      } finally {
        await folder.close();
      }
    }
  } finally {
    await fs.unlink(temporary).catch(error => {
      if (error.code !== "ENOENT") throw error;
    });
  }
}

async function ownerKey(file, safeStorage, platform) {
  if (platform === "linux" &&
      !["kwallet", "kwallet5", "kwallet6", "gnome_libsecret"].includes(safeStorage.getSelectedStorageBackend())) {
    throw new Error("A supported password store is unavailable.");
  }
  if (!(await safeStorage.isAsyncEncryptionAvailable())) throw new Error("OS secure storage is unavailable.");
  let encrypted;
  try {
    encrypted = await readEncryptedKey(file, platform);
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
    const keyBytes = randomBytes(32);
    try {
      const key = keyBytes.toString("base64url");
      encrypted = await safeStorage.encryptStringAsync(key);
      if (!protectedCiphertext(encrypted, platform)) throw new Error("A supported password store is unavailable.");
      try {
        await writeEncryptedKey(file, encrypted, platform);
        return key;
      } catch (writeError) {
        if (writeError.code !== "EEXIST") throw writeError;
        encrypted = await readEncryptedKey(file, platform);
      }
    } finally {
      keyBytes.fill(0);
    }
  }
  const { result: key, shouldReEncrypt } = await safeStorage.decryptStringAsync(encrypted);
  if (typeof key !== "string" || !/^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/.test(key)) {
    throw new Error("Invalid profile key.");
  }
  if (shouldReEncrypt === true) {
    const replacement = await safeStorage.encryptStringAsync(key);
    if (!protectedCiphertext(replacement, platform)) throw new Error("A supported password store is unavailable.");
    await writeEncryptedKey(file, replacement, platform, true);
  }
  return key;
}

function makeProfileVaultPoll({ origin, request, csrf, token, loadKey, stopping, audit }) {
  let polling = false;
  let failed = false;

  async function requestState() {
    const challenge = randomBytes(32).toString("hex");
    const headers = { Origin: origin, "X-CSRF-Token": csrf, "X-Profile-Vault-Challenge": challenge };
    const response = await request(keyRoute, { headers });
    if (response.status !== 200) throw new Error("Monitor refused profile key request.");
    const state = JSON.parse(response.body);
    const context = challenge + "\n" + csrf;
    if (!verifyState(state, token, context)) throw new Error("Monitor profile key proof did not verify.");
    return { state, context, headers };
  }

  return async function poll() {
    if (polling || stopping() || token?.length !== 32) return;
    polling = true;
    try {
      const initial = await requestState();
      if (!initial.state.enabled || !initial.state.needsKey || stopping()) return;
      let provision = { status: "unavailable" };
      try {
        provision = { status: "ready", key: await loadKey() };
      } catch {
        // The monitor records a generic secure storage failure.
      }
      if (stopping()) return;
      // The system wallet can remain locked while the user responds to a
      // prompt. Renew the proof and confirm opt-in before delivering the key.
      const fresh = await requestState();
      if (!fresh.state.enabled || !fresh.state.needsKey || stopping()) return;
      const body = sealProvision(token, fresh.context, provision);
      const response = await request(keyRoute, { method: "POST", body, headers: {
        ...fresh.headers, "Content-Type": "application/json", "Content-Length": Buffer.byteLength(body)
      } });
      if (response.status !== 204) throw new Error("Monitor refused profile key provision.");
      failed = false;
    } catch {
      if (!failed && !stopping()) audit("profile-vault-key-transport-failed");
      failed = true;
    } finally {
      polling = false;
    }
  };
}

module.exports = { makeProfileVaultPoll, ownerKey };
