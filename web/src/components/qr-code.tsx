import QRCode from "qrcode"

// QrCode draws a QR code to scan with a phone, with qrcode's own encoder (MIT; OpenClaw's web login draws its
// WhatsApp code with the same package), one square a dark module.
export function QrCode({ text, label }: { text: string; label: string }) {
  const { modules } = QRCode.create(text, { errorCorrectionLevel: "M" })
  const quiet = 2
  const size = modules.size + quiet * 2
  let path = ""
  for (let y = 0; y < modules.size; y++) {
    for (let x = 0; x < modules.size; x++) {
      if (modules.get(x, y)) path += `M${x + quiet} ${y + quiet}h1v1h-1z`
    }
  }

  // Black on white whatever the theme, as a phone's camera reads it.
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="100%" height="100%" fill="white"/><path d="${path}" fill="black"/></svg>`

  return (
    <img
      src={`data:image/svg+xml,${encodeURIComponent(svg)}`}
      alt={label}
      className="size-64 rounded-md"
    />
  )
}
