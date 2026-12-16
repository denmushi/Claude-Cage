/* Linux host shared clipboard helpers for rich-text/spreadsheet handling.
 *
 * Plain C11 only, so the logic can be unit-tested without GTK or WebKit. */
#ifndef CAGE_LINUX_SHARED_CLIPBOARD_H
#define CAGE_LINUX_SHARED_CLIPBOARD_H

#include <string.h>

/* Spreadsheet MIME targets advertised by Linux desktop apps (e.g. LibreOffice
 * Calc, Gnumeric, WPS/OnlyOffice) alongside a rendered image preview. */
static int clipboard_is_spreadsheet_target(const char *name) {
    return name && (
        !strcmp(name, "text/csv") ||
        !strcmp(name, "text/tab-separated-values") ||
        !strcmp(name, "application/x-libreoffice-tsvc") ||
        !strcmp(name, "application/vnd.oasis.opendocument.spreadsheet")
    );
}

static int clipboard_is_rich_text_target(const char *name) {
    return name && (
        !strcmp(name, "text/rtf") ||
        !strcmp(name, "application/rtf") ||
        !strcmp(name, "text/richtext")
    );
}

/* Compare two strings after normalizing CRLF and CR line endings to LF. */
static int clipboard_texts_equal_normalized(const char *a, const char *b) {
    if (!a || !b) return 0;
    while (*a || *b) {
        char ca = *a;
        if (ca == '\r') {
            a++;
            if (*a == '\n') a++;
            ca = '\n';
        } else if (ca) {
            a++;
        }
        char cb = *b;
        if (cb == '\r') {
            b++;
            if (*b == '\n') b++;
            cb = '\n';
        } else if (cb) {
            b++;
        }
        if (ca != cb) return 0;
    }
    return 1;
}

/* A guest may echo copied cell or rich text back with normalized Unix line
 * endings. Keep the host clipboard owner, formulas, and formatting when the
 * current selection already holds matching rich/spreadsheet text. */
static int clipboard_should_preserve_host_rich_text(
    int has_spreadsheet,
    int has_rich,
    const char *existing_text,
    const char *incoming_text
) {
    if (!incoming_text) return 0;
    if (!has_spreadsheet && !has_rich) return 0;
    if (existing_text && *existing_text) {
        return clipboard_texts_equal_normalized(existing_text, incoming_text);
    }
    return has_spreadsheet && *incoming_text == '\0';
}

#endif
