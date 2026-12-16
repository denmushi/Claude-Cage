package io.github.leexeo.cage.mobile;

public final class RequestCodesTest {
    public static void main(String[] args) {
        // Loading RequestCodes runs the static uniqueness check. These values
        // are the contract #1608 broke: the file chooser must not reuse the
        // install-permission or installer result codes.
        if (RequestCodes.PICK_WEB_MEDIA == RequestCodes.ALLOW_INSTALL
                || RequestCodes.PICK_WEB_MEDIA == RequestCodes.INSTALL) {
            throw new AssertionError("file chooser request code collides with an update request code");
        }
        if (RequestCodes.PICK_WEB_MEDIA != 45 || RequestCodes.ALLOW_INSTALL != 43 || RequestCodes.INSTALL != 44
                || RequestCodes.PICK_INVITATION != 41 || RequestCodes.SCAN != 42) {
            throw new AssertionError("unexpected request codes");
        }
        RequestCodes.requireUnique(new int[] {
            RequestCodes.PICK_INVITATION, RequestCodes.SCAN, RequestCodes.ALLOW_INSTALL,
            RequestCodes.INSTALL, RequestCodes.PICK_WEB_MEDIA,
        });
        try {
            RequestCodes.requireUnique(new int[] { 43, 43 });
            throw new AssertionError("duplicate activity request codes were accepted");
        } catch (IllegalStateException expected) {
            if (expected.getMessage() == null || !expected.getMessage().contains("43")) {
                throw new AssertionError("duplicate should name the request code", expected);
            }
        }
        System.out.println("ok");
    }
}
