#!/usr/bin/env python3
# SPDX-License-Identifier: MIT
"""Root-only owner password setup and recovery. Run on the Docker host."""
import argparse
import getpass
import hashlib
import hmac
import os
from pathlib import Path
import secrets
import subprocess
import sys
import tempfile

AUTH = Path("/etc/personal-mail/auth")
TARGET = AUTH / "owner.hash"


def verifier(password):
    if len(password) < 15 or len(password.encode()) > 1024 or password.strip() != password:
        raise ValueError("Choose at least 15 characters with no leading or trailing whitespace.")
    salt = secrets.token_bytes(16)
    key = hashlib.pbkdf2_hmac("sha256", password.encode(), salt, 600000, dklen=32)
    return f"pbkdf2-sha256:600000:{salt.hex()}:{key.hex()}\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--init", action="store_true", help="Set up an empty installation.")
    mode.add_argument("--reset", action="store_true", help="Replace the verifier and restart the mail service if running.")
    args = parser.parse_args()
    if os.geteuid() != 0 or not sys.stdin.isatty():
        sys.exit("Run as root from an interactive terminal. Never supply passwords on the command line.")
    os.umask(0o077)
    if AUTH.parent.is_symlink() or AUTH.is_symlink() or TARGET.is_symlink():
        sys.exit("Unexpected link in the owner credential path.")
    if args.reset and ((AUTH / "vault.json").exists() or os.getenv("MAIL_VAULT_FILE")):
        sys.exit("The vault must be rewrapped first. Follow the sealed storage recovery guide.")
    if args.init == TARGET.exists():
        sys.exit("Use --init for a new install or --reset for an existing owner.")
    running = subprocess.check_output([
        "docker", "ps", "-q",
        "--filter", "label=com.docker.compose.project=personal-mail",
        "--filter", "label=com.docker.compose.service=mail",
    ], text=True).split()
    if len(running) > 1 or (running and args.init):
        sys.exit("Unexpected running mail service. Check the Compose project first.")
    if running:
        mount = subprocess.check_output([
            "docker", "inspect", "-f",
            '{{range .Mounts}}{{if eq .Destination "/run/owner"}}{{.Source}}{{end}}{{end}}',
            running[0],
        ], text=True).strip()
        if mount != str(AUTH):
            sys.exit("This container does not use the designated owner verifier directory.")
    password = getpass.getpass("New owner password: ")
    if not hmac.compare_digest(password.encode(), getpass.getpass("Repeat owner password: ").encode()):
        sys.exit("Passwords differ. No changes made.")
    try:
        record = verifier(password)
    except ValueError as error:
        sys.exit(str(error))
    del password
    AUTH.mkdir(parents=True, exist_ok=True)
    os.chown(AUTH, 0, 65532)
    os.chmod(AUTH, 0o750)
    fd, name = tempfile.mkstemp(dir=AUTH)
    try:
        with os.fdopen(fd, "w") as file:
            file.write(record)
            file.flush()
            os.fchown(file.fileno(), 0, 65532)
            os.fchmod(file.fileno(), 0o440)
            os.fsync(file.fileno())
        if running:
            subprocess.run(["docker", "stop", running[0]], check=True, stdout=subprocess.DEVNULL)
        os.replace(name, TARGET)
    finally:
        Path(name).unlink(missing_ok=True)
    if running:
        subprocess.run(["docker", "start", running[0]], check=True, stdout=subprocess.DEVNULL)
        print("Owner password reset. Sign in again and reconnect Gmail.")
    else:
        print("Owner verifier saved. It will be used when the mail service starts.")


if __name__ == "__main__":
    main()
