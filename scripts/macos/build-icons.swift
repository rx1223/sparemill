import AppKit

// Rasterize the vector artwork at each native size before iconutil assembles the ICNS.
let source = URL(fileURLWithPath: CommandLine.arguments[1])
let output = URL(fileURLWithPath: CommandLine.arguments[2])

for role in ["coordinator", "runner"] {
    let artwork = source.appendingPathComponent("\(role).svg")
    let iconset = output.appendingPathComponent("\(role).iconset")
    guard let image = NSImage(contentsOf: artwork) else {
        fatalError("Cannot load \(artwork.path)")
    }
    try FileManager.default.createDirectory(at: iconset, withIntermediateDirectories: true)
    for points in [16, 32, 128, 256, 512] {
        for scale in [1, 2] {
            let size = points * scale
            let suffix = scale == 2 ? "@2x" : ""
            let file = iconset.appendingPathComponent("icon_\(points)x\(points)\(suffix).png")
            guard let bitmap = NSBitmapImageRep(
                bitmapDataPlanes: nil, pixelsWide: size, pixelsHigh: size, bitsPerSample: 8,
                samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
                bytesPerRow: 0, bitsPerPixel: 0),
                let context = NSGraphicsContext(bitmapImageRep: bitmap) else {
                fatalError("Cannot allocate \(file.lastPathComponent)")
            }
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = context
            image.draw(in: NSRect(x: 0, y: 0, width: size, height: size))
            NSGraphicsContext.restoreGraphicsState()
            guard let data = bitmap.representation(using: .png, properties: [:]) else {
                fatalError("Cannot encode \(file.lastPathComponent)")
            }
            try data.write(to: file)
        }
    }
}
