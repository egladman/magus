### Changed

- Breaking for SDK callers: **the revision readers say what they return.** `RevisionFileReader.ReadFileAt` is
  `ReadRevisionFile`, `RevisionLister.ListFilesAt` is `ListRevisionFiles` and
  `ContentIdentifier.ContentIDsAt` is `RevisionContentIDs`, on every driver. A Go caller
  of the old names stops compiling; the arguments and results are unchanged.
