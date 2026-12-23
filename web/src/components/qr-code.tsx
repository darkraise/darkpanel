import { useMemo } from "react"
import qrcode from "qrcode-generator"

export interface QrCodeProps {
  value: string
  label: string
  // How much of the picture may be spoiled: L 7 %, M 15 %. A long value needs L, so
  // that a camera can still tell its modules apart.
  level?: "L" | "M"
  className: string
}

// QrCode draws value as modules of an SVG path. Scanners need dark modules on a
// light ground, so it keeps white and black in both themes.
export function QrCode({ value, label, level = "M", className }: QrCodeProps) {
  const { size, path } = useMemo(() => {
    const qr = qrcode(0, level)
    qr.addData(value)
    qr.make()
    const n = qr.getModuleCount()
    let d = ""
    for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) if (qr.isDark(r, c)) d += `M${c + 4} ${r + 4}h1v1h-1z`
    return { size: n + 8, path: d }
  }, [value, level])
  return (
    <svg role="img" aria-label={label} viewBox={`0 0 ${size} ${size}`} className={`self-center rounded-md bg-white text-black ${className}`}>
      <path d={path} fill="currentColor" />
    </svg>
  )
}
