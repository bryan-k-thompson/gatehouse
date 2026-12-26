# Homebrew formula. Made by the release build; copy it to a tap as Formula/gatehouse.rb.
class Gatehouse < Formula
  desc "Give coding agents jobs, check the work, approve it, merge it"
  homepage "@HOMEPAGE@"
  version "@VERSION@"
  license "@LICENSE@"

  on_macos do
    on_arm do
      url "@URL@/download/v@VERSION@/gatehouse_@VERSION@_darwin_arm64.tar.gz"
      sha256 "@SHA_DARWIN_ARM64@"
    end
    on_intel do
      url "@URL@/download/v@VERSION@/gatehouse_@VERSION@_darwin_amd64.tar.gz"
      sha256 "@SHA_DARWIN_AMD64@"
    end
  end
  on_linux do
    on_arm do
      url "@URL@/download/v@VERSION@/gatehouse_@VERSION@_linux_arm64.tar.gz"
      sha256 "@SHA_LINUX_ARM64@"
    end
    on_intel do
      url "@URL@/download/v@VERSION@/gatehouse_@VERSION@_linux_amd64.tar.gz"
      sha256 "@SHA_LINUX_AMD64@"
    end
  end

  depends_on "git"

  def install
    bin.install "gatehouse"
    doc.install "NOTICE", *Dir["*.md"]
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/gatehouse version")
  end
end
