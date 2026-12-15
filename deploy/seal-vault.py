#!/usr/bin/env python3
# SPDX-License-Identifier: MIT
"""Create a new password-wrapped vault without replacing the original key or verifier."""
import argparse
import getpass
import hashlib
import hmac
import json
import os
from pathlib import Path
import secrets
import sys

from cryptography.hazmat.primitives.ciphers.aead import AESGCM

NAMES = ("OPENAI_API_KEY", "TYPESAFE_API_KEY", "GMAIL_CLIENT_SECRET", "LLM_API_KEY")


def wrap(key, providers, password, verifier):
    algorithm, rounds, original_salt, digest = verifier.strip().split(":")
    if (algorithm, rounds) != ("pbkdf2-sha256", "600000") or len(key) != 32:
        raise ValueError("Invalid verifier or mail key")
    derive = lambda salt: hashlib.pbkdf2_hmac("sha256", password, salt, 600000, dklen=32)
    if not hmac.compare_digest(derive(bytes.fromhex(original_salt)), bytes.fromhex(digest)):
        raise ValueError("Owner password did not match")
    salt, nonce = secrets.token_bytes(16), secrets.token_bytes(12)
    body = json.dumps({"mailKey": key.hex(), "providers": providers}).encode()
    sealed = AESGCM(derive(salt)).encrypt(nonce, body, b"mailcraft/vault/1")
    return json.dumps({"version": 1, "salt": salt.hex(), "ciphertext": (nonce + sealed).hex()})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--key", type=Path, required=True)
    parser.add_argument("--verifier", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if not sys.stdin.isatty():
        sys.exit("Use an interactive terminal.")
    os.umask(0o077)
    try:
        secret = getpass.getpass("Current owner password: ").encode()
        data = wrap(bytes.fromhex(args.key.read_text().strip()),
                    {k: os.environ[k] for k in NAMES if os.environ.get(k)},
                    secret, args.verifier.read_text())
        with args.out.open("x") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
    except (ValueError, OSError):
        sys.exit("Check the key, verifier, password and unused output path.")


if __name__ == "__main__":
    main()
