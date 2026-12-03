#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
VENV_DIR="${PYTHON_VALIDATION_VENV:-$ROOT/.venv}"

select_python() {
  if [[ -n "${PYTHON_VALIDATION_PYTHON:-}" ]]; then
    PYTHON_BIN="$PYTHON_VALIDATION_PYTHON"
    return
  fi

  local candidate
  for candidate in python3.12 python3.13 python3; do
    if command -v "$candidate" >/dev/null 2>&1; then
      PYTHON_BIN="$candidate"
      return
    fi
  done

  echo "No suitable Python interpreter found; set PYTHON_VALIDATION_PYTHON." >&2
  exit 1
}
select_python

usage() {
  cat <<USAGE
Usage: scripts/python-validation.sh [lint|unit-test|all]

Environment:
  PYTHON_VALIDATION_PYTHON  Python used to create the validation venv (default: preferred 3.12/3.13, then python3)
  PYTHON_VALIDATION_VENV    Validation venv location (default: .venv)
USAGE
}

ensure_venv() {
  if [[ ! -x "$VENV_DIR/bin/python" ]]; then
    "$PYTHON_BIN" -m venv "$VENV_DIR"
  fi
}

install_tools() {
  ensure_venv
  "$VENV_DIR/bin/python" -m pip install --quiet --disable-pip-version-check \
    -r "$ROOT/requirements-validation.txt"
}

install_runtime_requirements() {
  local -a args=()
  while IFS= read -r requirements; do
    args+=( -r "$requirements" )
  done < <(
    find "$ROOT" \
      \( -name .git -o -name .venv -o -name venv -o -name __pycache__ \
         -o -name vendor -o -name _worktrees \) -prune -o \
      -type f -name requirements.txt -print | sort
  )

  if (( ${#args[@]} )); then
    "$VENV_DIR/bin/python" -m pip install --quiet --disable-pip-version-check "${args[@]}"
  fi
}

run_lint() {
  install_tools
  (
    cd "$ROOT"
    "$VENV_DIR/bin/python" -m ruff check .
  )
}

run_unit_tests() {
  install_tools
  install_runtime_requirements
  (
    cd "$ROOT"
    "$VENV_DIR/bin/python" -m pytest
  )
}

case "${1:-all}" in
  lint)
    run_lint
    ;;
  unit-test)
    run_unit_tests
    ;;
  all)
    run_lint
    run_unit_tests
    ;;
  -h|--help|help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
