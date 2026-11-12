// The build of the extension files. The repository copy says 'source'; oko
// writes the hash of the files it carries when it writes the folder Chrome
// loads (extension.Write), and the bridge tells the extension its own build
// after the handshake, so a stale extension can reload itself.
export const BUILD = 'source';
