### Fixed

- **A push judgment that runs out of time resumes on retry.** The read now keeps each finished revision comparison, asks git in batches, and stops once every file is covered, so each attempt starts where the last stopped. A timeout still refuses.
