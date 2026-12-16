# Sourced by the native Linux desktop build and packaging scripts.
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64)  arch=amd64; deps_dir="$PWD/_output/linux-deps" ;;
  Linux/aarch64) arch=arm64; deps_dir="$PWD/_output/linux-deps/arm64" ;;
  *) echo 'Build the desktop on x86_64 or aarch64 Linux.' >&2; exit 1 ;;
esac
build_dir="$PWD/_output/linux-$arch"
