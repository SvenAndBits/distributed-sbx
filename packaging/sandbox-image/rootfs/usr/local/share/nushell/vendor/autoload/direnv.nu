# https://www.nushell.sh/cookbook/direnv.html (Nushell >= 0.104).
# Source: https://github.com/nushell/nushell.github.io/blob/0f3ba1faff5878a29b4f8260b2b26953668f708a/cookbook/direnv.md
# Last cookbook change: 1199382231a4d67a91baed1439863436ca91061e.
# Source SHA-256: 7c139fe1cea03e2ecee4e482e741913b4c05162582bcd2dfe841dc20b0041a42.
# License: https://github.com/nushell/nushell.github.io/blob/0f3ba1faff5878a29b4f8260b2b26953668f708a/LICENSE
# License SHA-256: e340adb656c377e1f74a135f8659a1869a8c7fbe8a97ff23e1e29a755c22a6f2.
# The cookbook's optional missing-direnv branch is omitted: the guest image installs direnv.
#
# MIT License
#
# Copyright (c) 2021 Nushell Project
#
# Permission is hereby granted, free of charge, to any person obtaining a copy
# of this software and associated documentation files (the "Software"), to deal
# in the Software without restriction, including without limitation the rights
# to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
# copies of the Software, and to permit persons to whom the Software is
# furnished to do so, subject to the following conditions:
#
# The above copyright notice and this permission notice shall be included in all
# copies or substantial portions of the Software.
#
# THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
# IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
# FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
# AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
# LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
# OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
# SOFTWARE.
use std/config *

# Preserve hooks installed by other shell initialization.
$env.config.hooks.env_change.PWD = $env.config.hooks.env_change.PWD? | default []
$env.config.hooks.env_change.PWD ++= [{||
  direnv export json | from json | default {} | update cells --columns [ PATH ] {
    # direnv exports PATH as a string; Nushell uses a list.
    do (env-conversions).path.from_string $in
  } | load-env
}]
