# brew tap madrazaldi/sluice https://github.com/madrazaldi/sluice
# brew install --cask sluice
cask "sluice" do
  version :latest
  sha256 :no_check

  url "https://github.com/madrazaldi/sluice/releases/latest/download/sluice-macos.zip"
  name "sluice"
  desc "Split tunneling for Tailscale exit nodes"
  homepage "https://github.com/madrazaldi/sluice"

  app "sluice.app"
  binary "#{appdir}/sluice.app/Contents/MacOS/sluice"

  uninstall_preflight do
    system_command "#{appdir}/sluice.app/Contents/MacOS/sluice", args: ["uninstall"], must_succeed: false
  end

  zap trash: "~/Library/Application Support/sluice"
end
