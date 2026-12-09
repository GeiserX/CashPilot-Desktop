# Written by packaging/render.sh in https://github.com/GeiserX/CashPilot-Desktop; copy it to the tap's Casks/.
cask "cashpilot-desktop" do
  arch arm: "arm64", intel: "amd64"

  version "0.32.0"
  sha256 arm:   "34e71931929dbc090f585a80794b952d6f5a91ac2cf127d95fc616dab828fe6f",
         intel: "0000000000000000000000000000000000000000000000000000000000000000"

  url "https://github.com/GeiserX/CashPilot-Desktop/releases/download/v#{version}/CashPilot-Desktop-darwin-#{arch}.zip"
  name "CashPilotClub Desktop"
  desc "Deploy and track bandwidth sharing, DePIN, mining, GPU and storage earners"
  homepage "https://github.com/GeiserX/CashPilot-Desktop"

  livecheck do
    url :url
    strategy :github_latest
  end

  depends_on macos: ">= :monterey"

  app "cashpilot-desktop.app"

  # Unloading alone leaves the plist, which launchd loads again at the next login
  # and which then points into the removed app.
  uninstall launchctl: "cloud.cashpilot.desktop.helper",
            delete:    "~/Library/LaunchAgents/cloud.cashpilot.desktop.helper.plist"

  zap trash: [
    "~/Library/Application Support/com.cashpilot.desktop",
    "~/Library/LaunchAgents/cloud.cashpilot.desktop.helper.plist",
    "~/Library/Preferences/com.wails.cashpilot-desktop.plist",
    "~/Library/WebKit/com.wails.cashpilot-desktop",
  ]
end
