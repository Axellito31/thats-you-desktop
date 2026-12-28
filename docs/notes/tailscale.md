# Playing over Tailscale

By default the game fills the phone join link with a local LAN address automatically. That is the
right choice when the phone is on the same Wi-Fi network as the computer.

If the phone opens the page but shows **“No game found”**, the phone probably cannot reach that LAN
address. When both devices use Tailscale, point the game at the computer's Tailscale IPv4 address
instead.

## Find the computer's Tailscale address

On the computer running the game:

```sh
tailscale ip -4
```

It usually looks like `100.x.y.z`.

## Make the game advertise that address

Do not edit the `iwyk-net.json` next to the game for a permanent setting: a rebuild can replace it.
Create or edit the user configuration file instead:

- **Windows:**
  ```text
  %LOCALAPPDATA%Low\Wish Studios Ltd\That's You!™\iwyk-net.json
  ```
- **macOS:**
  ```text
  ~/Library/Application Support/Wish Studios Ltd/That's You!™/iwyk-net.json
  ```

Set it to:

```json
{
  "lan_ip": "100.x.y.z"
}
```

Replace `100.x.y.z` with the address returned by `tailscale ip -4`.

Then:

1. Quit the game completely.
2. Start it again.
3. Wait for the join QR code.
4. Make sure Tailscale is enabled on the phone and the computer.
5. Scan the new QR code.

The phone must be able to reach UDP port `47000` on the computer through Tailscale. If it still
cannot join, check the firewall and allow `ThatsYou.exe` / UDP `47000` on private networks.

## Return to a normal local network

Remove `lan_ip` from the user configuration file, or set it to an empty string:

```json
{
  "lan_ip": ""
}
```

Restart the game and scan the new QR code. The game will choose a local LAN address automatically
again.
