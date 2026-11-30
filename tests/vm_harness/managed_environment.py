"""Private scratch and user configuration for managed Nix/Git clients.

This is a trusted local launcher, not a security sandbox for arbitrary code.
The system Nix daemon and repository-local configuration remain trusted.
"""

import contextlib
import tempfile
from pathlib import Path


@contextlib.contextmanager
def isolated_client(environment):
    """Use a unique home and cache for this invocation without changing os.environ."""
    with tempfile.TemporaryDirectory(prefix="aginctus-managed-") as scratch:
        root = Path(scratch)
        paths = {
            "HOME": "home",
            "XDG_CONFIG_HOME": "config",
            "XDG_CACHE_HOME": "cache",
            "XDG_DATA_HOME": "data",
            "XDG_STATE_HOME": "state",
            "TMPDIR": "tmp",
        }
        env = dict(environment)
        for key, name in paths.items():
            directory = root / name
            directory.mkdir(mode=0o700)
            env[key] = str(directory)
        nix_config = root / "nix.conf"
        nix_config.touch(mode=0o600)
        env.update({
            "NIX_USER_CONF_FILES": str(nix_config),
            "NIX_REMOTE": "daemon",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_GLOBAL": "/dev/null",
            "GIT_TERMINAL_PROMPT": "0",
        })
        yield env
