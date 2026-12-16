// Package library manages the destination photo library: the folder PhotoSorter
// imports into, and the hash database that lets it skip media already there.
//
// Every file in the library is identified by the xxhash of its bytes ([Hash]). The
// hashes live in [DB], an SQLite file named [DBFileName] at the library root. Files
// put into the library by other means are noticed with [Unrecorded] and registered with
// [Sync], which hashes whatever on disk is new or changed since the database last saw
// it. [Scan] lists the media on disk. [Reorganize] moves top-level dated folders into
// year folders, and [PlaceFile] puts a file under a free name without ever overwriting
// one.
//
// Only one process can have a library's database open at a time (see [Open]), so
// nothing here has to allow for another run changing the same library. A dry run reads
// it with [OpenReadOnly], which never writes to the library folder.
package library
