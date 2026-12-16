/* C11 unit tests for desktop/linux/shared-clipboard.h (no GTK or WebKit). */
#include "shared-clipboard.h"

#include <assert.h>
#include <stdio.h>

int main(void) {
    /* 1. Linux spreadsheet and rich-text MIME targets. */
    assert(clipboard_is_spreadsheet_target("text/csv"));
    assert(clipboard_is_spreadsheet_target("text/tab-separated-values"));
    assert(clipboard_is_spreadsheet_target("application/x-libreoffice-tsvc"));
    assert(clipboard_is_spreadsheet_target("application/vnd.oasis.opendocument.spreadsheet"));
    assert(!clipboard_is_spreadsheet_target("text/rtf"));
    assert(!clipboard_is_spreadsheet_target("text/html"));
    assert(!clipboard_is_spreadsheet_target("image/png"));
    assert(!clipboard_is_spreadsheet_target("UTF8_STRING"));
    assert(!clipboard_is_spreadsheet_target("Biff12"));
    assert(!clipboard_is_spreadsheet_target("Biff8"));
    assert(!clipboard_is_spreadsheet_target("Biff5"));
    assert(!clipboard_is_spreadsheet_target("XML Spreadsheet"));
    assert(!clipboard_is_spreadsheet_target(""));
    assert(!clipboard_is_spreadsheet_target(NULL));

    assert(clipboard_is_rich_text_target("text/rtf"));
    assert(clipboard_is_rich_text_target("application/rtf"));
    assert(clipboard_is_rich_text_target("text/richtext"));
    assert(!clipboard_is_rich_text_target("text/csv"));
    assert(!clipboard_is_rich_text_target("text/html"));
    assert(!clipboard_is_rich_text_target("Biff12"));
    assert(!clipboard_is_rich_text_target(NULL));

    /* 2. Line-ending normalization comparison. */
    assert(clipboard_texts_equal_normalized("A\tB\r\n1\t2\r\n", "A\tB\n1\t2\n"));
    assert(clipboard_texts_equal_normalized("A\tB\r1\t2\r", "A\tB\n1\t2\n"));
    assert(clipboard_texts_equal_normalized("a\r\r\nb", "a\n\nb"));
    assert(clipboard_texts_equal_normalized("", ""));
    assert(!clipboard_texts_equal_normalized("a\n", "a"));
    assert(!clipboard_texts_equal_normalized("a", "b"));
    assert(!clipboard_texts_equal_normalized(NULL, ""));
    assert(!clipboard_texts_equal_normalized("", NULL));

    /* 3. Host clipboard preservation when guest echoes identical text. */
    assert(clipboard_should_preserve_host_rich_text(1, 0, "A\tB\r\n1\t2", "A\tB\n1\t2"));
    assert(clipboard_should_preserve_host_rich_text(1, 0, "A\tB\r1\t2", "A\tB\n1\t2"));
    assert(!clipboard_should_preserve_host_rich_text(1, 0, "A\tB\r\n1\t2", "different guest text"));
    assert(clipboard_should_preserve_host_rich_text(1, 0, "", ""));
    assert(clipboard_should_preserve_host_rich_text(1, 0, NULL, ""));
    assert(!clipboard_should_preserve_host_rich_text(1, 0, "", "guest text"));

    assert(clipboard_should_preserve_host_rich_text(0, 1, "hello\r\nworld", "hello\nworld"));
    assert(!clipboard_should_preserve_host_rich_text(0, 1, "hello", "world"));
    assert(!clipboard_should_preserve_host_rich_text(0, 1, "", ""));
    assert(!clipboard_should_preserve_host_rich_text(0, 1, NULL, ""));

    assert(!clipboard_should_preserve_host_rich_text(0, 0, "plain hello", "plain hello"));
    assert(!clipboard_should_preserve_host_rich_text(1, 1, "hello", NULL));

    puts("Linux shared-clipboard unit tests: all checks passed.");
    return 0;
}
