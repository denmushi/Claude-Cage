package io.github.leexeo.cage.mobile;

import java.util.HashSet;

// Request codes for startActivityForResult. MainActivity.onActivityResult
// forwards to AppUpdate first, and AppUpdate returns as soon as it recognizes
// a code. A repeated value is therefore handled as an update result, and the
// other callback never runs. Permission request codes use a different callback
// and stay with the activity that requests them.
final class RequestCodes {
    static final int PICK_INVITATION = 41;
    static final int SCAN = 42;
    static final int ALLOW_INSTALL = 43;
    static final int INSTALL = 44;
    static final int PICK_WEB_MEDIA = 45;

    static {
        requireUnique(new int[] {
            PICK_INVITATION, SCAN, ALLOW_INSTALL, INSTALL, PICK_WEB_MEDIA,
        });
    }

    static void requireUnique(int[] codes) {
        HashSet<Integer> seen = new HashSet<>();
        for (int code : codes) {
            if (!seen.add(code)) throw new IllegalStateException("duplicate activity request code: " + code);
        }
    }

    private RequestCodes() {}
}
