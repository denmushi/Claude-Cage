import Cocoa

private final class LazyProbeProvider: NSObject, NSPasteboardItemDataProvider {
    let values: [NSPasteboard.PasteboardType: Data]
    var requested: [NSPasteboard.PasteboardType] = []

    init(_ values: [NSPasteboard.PasteboardType: Data]) {
        self.values = values
    }

    func pasteboard(_ pasteboard: NSPasteboard?, item: NSPasteboardItem, provideDataForType type: NSPasteboard.PasteboardType) {
        requested.append(type)
        if let data = values[type] {
            item.setData(data, forType: type)
        }
    }
}

private struct SharedClipboardTestFailure: Error, CustomStringConvertible {
    let description: String
}

@main
enum SharedClipboardTests {
    static func check(_ condition: Bool, _ message: String, line: UInt = #line) throws {
        if !condition { throw SharedClipboardTestFailure(description: "SharedClipboardTests failed at line \(line): \(message)") }
    }

    static func makeBoard() -> NSPasteboard {
        let board = NSPasteboard.withUniqueName()
        board.clearContents()
        return board
    }

    static func main() throws {
        let pngHeader = Data([0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A])
        let tiffHeader = Data([0x49, 0x49, 0x2A, 0x00])
        let objDesc = NSPasteboard.PasteboardType("com.microsoft.Object-Descriptor")
        let biff12 = NSPasteboard.PasteboardType("com.microsoft.Excel-Biff-12")

        // 1. Excel-like cell copy WITHOUT public.rtf (exact #1566 scenario):
        // must return text and NEVER materialize lazy TIFF/PNG previews.
        do {
            let board = makeBoard()
            defer { board.releaseGlobally() }
            let provider = LazyProbeProvider([
                .string: Data("A\tB\r\n1\t2".utf8),
                .html: Data("<table><tr><td>A</td><td>B</td></tr></table>".utf8),
                .tiff: tiffHeader,
                .png: pngHeader,
                objDesc: Data([1, 2, 3]),
            ])
            let item = NSPasteboardItem()
            item.setDataProvider(provider, forTypes: [.string, .html, .tiff, .png, objDesc])
            try check(board.writeObjects([item]), "write Excel-like lazy item")

            try check(CageSharedClipboard.text(board) == "A\tB\r\n1\t2", "Excel cells without RTF must read as text")
            try check(!provider.requested.contains(.tiff), "Excel cells must not read lazy public.tiff")
            try check(!provider.requested.contains(.png), "Excel cells must not read lazy public.png")

            // Echoing the same text with Unix or classic Mac newlines must preserve host ownership.
            try check(CageSharedClipboard.shouldPreserveHostRichText(board, incomingText: "A\tB\n1\t2"), "preserve host Excel clipboard on LF echo")
            try check(CageSharedClipboard.shouldPreserveHostRichText(board, incomingText: "A\tB\r1\t2"), "preserve host Excel clipboard on CR echo")
            try check(!CageSharedClipboard.shouldPreserveHostRichText(board, incomingText: "different guest text"), "allow overwrite for different guest text")
        }

        // 2. Empty formatted Excel cell with Biff12 + TIFF preview must stay text ("") and never read TIFF.
        do {
            let board = makeBoard()
            defer { board.releaseGlobally() }
            let provider = LazyProbeProvider([
                .string: Data(),
                .tiff: tiffHeader,
                biff12: Data([0x01]),
            ])
            let item = NSPasteboardItem()
            item.setDataProvider(provider, forTypes: [.string, .tiff, biff12])
            try check(board.writeObjects([item]), "write empty formatted Excel cell")

            try check(CageSharedClipboard.text(board) == "", "empty formatted cell must not fall back to image")
            try check(!provider.requested.contains(.tiff), "empty formatted cell must not materialize TIFF preview")
            try check(CageSharedClipboard.shouldPreserveHostRichText(board, incomingText: ""), "preserve empty formatted cell on empty echo")
        }

        // 3. Browser "Copy Image" (PNG + HTML + plain-text URL) must remain an image (text == nil).
        do {
            let board = makeBoard()
            defer { board.releaseGlobally() }
            let item = NSPasteboardItem()
            item.setString("https://example.com/photo.png", forType: .string)
            item.setString("<img src=\"https://example.com/photo.png\">", forType: .html)
            item.setData(pngHeader, forType: .png)
            try check(board.writeObjects([item]), "write web image item")

            try check(CageSharedClipboard.text(board) == nil, "web image with HTML and URL must stay image")
        }

        // 4. Pure Office picture/shape copy (Object-Descriptor + TIFF, no plain text) must remain an image.
        do {
            let board = makeBoard()
            defer { board.releaseGlobally() }
            let item = NSPasteboardItem()
            item.setData(tiffHeader, forType: .tiff)
            item.setData(Data([1, 2, 3]), forType: objDesc)
            try check(board.writeObjects([item]), "write Office picture item")

            try check(CageSharedClipboard.text(board) == nil, "Office picture without plain text must stay image")
        }

        // 5. Plain text copy continues to read as text and is not treated as rich text.
        do {
            let board = makeBoard()
            defer { board.releaseGlobally() }
            board.setString("plain hello", forType: .string)
            try check(CageSharedClipboard.text(board) == "plain hello", "plain text reads normally")
            try check(!CageSharedClipboard.shouldPreserveHostRichText(board, incomingText: "plain hello"), "plain text is not rich text")
        }

        print("PASS: macOS shared clipboard Excel/spreadsheet, lazy-provider isolation, web image priority, and host preservation tests")
    }
}
