# Resource 24 piece manifests

The piece manifest commits to bytes. Transfer permission comes from the authenticated attachment. This work adds the manifest and verification code. Existing chat attachments, including their upload limits and /tmx/file/1.0.0 and /tmx/file/1.1.0, retain their current behavior.

## Version 1 encoding

Big-endian encoding contains the eight ASCII bytes TMXPIECE, a 16-bit version, a 64-bit file length, a 32-bit nominal piece length, a 32-bit piece count, the 32-byte whole-file SHA-256, and one 32-byte SHA-256 per piece in ascending index order. Piece i starts at i × piece length and ends at the next piece or EOF. Empty files have no pieces and carry the SHA-256 of an empty byte stream.

The default piece is 4 MiB. A writer may choose a nominal size between 64 KiB and 16 MiB, with at most 32,768 entries. The largest manifest is 1,048,634 bytes. Decoding checks the file geometry against the advertised digest count before allocating the table. Building and verifying streams use a 64 KiB read buffer. A source must be immutable while it is hashed.

The manifest ID is lowercase hexadecimal SHA-256 of the domain bytes tmx/p2p/piece-manifest/id/v1 followed by a NUL and the canonical manifest encoding. The whole-file SHA-256 stays separate, so differently divided versions of the same bytes have different manifest IDs and the same final file digest.

## Authenticated exchange for integration

- Announce the manifest ID and file size on an authenticated chat attachment row. Bind the announcement to the publishing peer, chat and file ID using existing chat membership checks.
- Give manifest and piece requests a new negotiated protocol. On every request, resolve the ID against the local attachment and recheck the requesting connection's peer ID, current chat membership and access to that attachment. Matching the manifest ID authenticates the expected bytes.
- Page manifest bytes on limited relay circuits under the range budget. Verify the complete manifest ID against the announcement before requesting pieces. An index selects one manifest-defined piece. A bounded subrange within that piece can travel through a relay when the piece is larger than a circuit can carry.
- Keep seeder availability inside the authorized chat. Advertise only verified pieces, and check membership on every new request.
- Mark a piece complete once its exact length and SHA-256 pass and the bytes are durable. On completion, check the whole-file SHA-256 before placing the assembled file. Apply existing transfer scheduling, byte limits and recipient policy to the new transport.
