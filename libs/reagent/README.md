# reagent

`reagent` defines shared records and enums for generated language bindings,
wire formats and storage.

## What belongs here

- The one declaration of a shape, such as a record's header or a closed set's members.
- An encoder for those shapes.

## What does not

- Code that reads files, the network or the environment.
- State that changes after the program starts.
- A second copy of a shape declared elsewhere.

Only a person adds a package.

## Packages

- [object](object/) tells a reader which version of a record it received.
- [enum](enum/) lists the cases of a closed string type; the zero value means unset.
