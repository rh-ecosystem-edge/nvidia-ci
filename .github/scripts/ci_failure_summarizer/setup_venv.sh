#!/bin/bash
# Script to create a clean Python venv for CI Failure Summarizer
#
# Usage:
#   ./setup_venv.sh
#
# After setup, activate with:
#   source venv/bin/activate

set -euo pipefail  # Exit on error, undefined vars, and pipe failures

cd "$(dirname "$0")"

# Clean up AppImage pollution from environment (for Cursor IDE users)
unset APPIMAGE 2>/dev/null || true
unset APPDIR 2>/dev/null || true
unset LD_LIBRARY_PATH 2>/dev/null || true
unset PERLLIB 2>/dev/null || true
unset QT_PLUGIN_PATH 2>/dev/null || true
unset GSETTINGS_SCHEMA_DIR 2>/dev/null || true

# Reset PATH to standard system directories only (keep /bin,/sbin for broader compat)
export PATH=/usr/local/bin:/usr/local/sbin:/usr/bin:/usr/sbin:/bin:/sbin

# Add user bin directories if they exist
[ -d "$HOME/.local/bin" ] && export PATH="$PATH:$HOME/.local/bin"
[ -d "$HOME/bin" ] && export PATH="$PATH:$HOME/bin"

# Optionally unset XDG_DATA_DIRS if it contains AppImage paths
if [[ "${XDG_DATA_DIRS:-}" == *"/tmp/.mount_"* ]]; then
    unset XDG_DATA_DIRS
fi

# Remove old venv if it exists
rm -rf venv

# Create fresh venv with real Python
echo "Creating virtual environment..."
PYTHON="$(command -v python3 || true)"
if [[ -z "$PYTHON" ]]; then
  echo "python3 not found on PATH; please install Python 3 and re-run." >&2
  exit 1
fi
"$PYTHON" -m venv venv

# Install dependencies
echo "Installing dependencies..."
venv/bin/pip install --upgrade pip
venv/bin/pip install -r requirements.txt

echo ""
echo "✅ Virtual environment created successfully!"
echo ""
echo "Python: $(venv/bin/python --version)"
echo "Location: $(pwd)/venv"
echo ""
echo "To activate:"
echo "  source $(pwd)/venv/bin/activate"
echo ""
echo "To test locally with llama.cpp and Qwen3:"
echo "  1. Download and verify the model:"
echo "       mkdir -p \"\$HOME/.cache/llama.cpp/models\""
echo "       curl -fsSL https://huggingface.co/Qwen/Qwen3-1.7B-GGUF/resolve/main/Qwen3-1.7B-Q8_0.gguf \\"
echo "         -o \"\$HOME/.cache/llama.cpp/models/Qwen3-1.7B-Q8_0.gguf\""
echo "       echo \"061b54daade076b5d3362dac252678d17da8c68f07560be70818cace6590cb1a  \$HOME/.cache/llama.cpp/models/Qwen3-1.7B-Q8_0.gguf\" | sha256sum -c -"
echo "  2. Start llama.cpp:"
echo "       docker run --rm -d --name llama-server \\"
echo "         -p 127.0.0.1:8080:8080 \\"
echo "         -v \"\$HOME/.cache/llama.cpp/models:/models:Z\" \\"
echo "         ghcr.io/ggml-org/llama.cpp:server@sha256:bb30a85b3f1963cb1b731c0dc989a6762a5e9cfbb19005796aa0ee9cd8e01ba1 \\"
echo "         -m /models/Qwen3-1.7B-Q8_0.gguf --host 0.0.0.0 --port 8080 --reasoning off"
echo "  3. Run:"
echo "     source venv/bin/activate"
echo "     export PROW_URL='https://prow.ci.openshift.org/view/gs/...'"
echo "     export LLAMA_CPP_URL=http://localhost:8080/v1"
echo "     export LLAMA_CPP_MODEL=Qwen3-1.7B-Q8_0"
echo "     python analyze.py"
echo ""
