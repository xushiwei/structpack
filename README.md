# structpack

Reports Go structs that would become smaller if their fields were reordered.
It is built on the
[fieldalignment](https://pkg.go.dev/golang.org/x/tools/go/analysis/passes/fieldalignment)
analyzer. Suggestions are printed to stderr; source files are never modified.

## Build

    go mod tidy
    go build

Requires Go 1.26 or later.

## Usage

    structpack                   # same as: structpack .
    structpack ./...
    structpack -test=false ./...
    GOARCH=386 structpack ./...  # compute sizes for another platform

Exit status: 0 if nothing was found, 1 if some struct can be smaller, 2 on errors.

## Example

    ./foo.go:3:10: Foo has size 32 but the optimal size is 24 leading to a waste of 8 bytes (25%)
      current:
        type Foo struct {
        	a int
        	b bool
        	c int
        	d uint8
        }
      suggested:
        type Foo struct {
        	a int
        	c int
        	b bool
        	d uint8
        }

## Differences from plain fieldalignment

- Only size reductions are reported, not pointer-byte (GC scanning) improvements.
- The suggested struct is printed along with the current one.
- Generated files, structs whose size depends on a type parameter, and structs
  containing `structs.HostLayout` are skipped.

## Limitations

- The suggestion drops field comments (tags are kept). Move comments by hand.
- The suggested order also groups pointer fields, so fields of equal alignment
  may move even when that does not affect the size.
- Size reports are recognized by their message text. Run `go test` after
  upgrading `golang.org/x/tools`.

## Check before reordering

The tool cannot tell whether the field order matters. Look out for:

- unkeyed composite literals such as `Foo{1, true, 2, 3}`;
- layouts used by binary I/O, cgo, assembly or `unsafe.Offsetof`;
- serialized output (`encoding/json` and others), which follows field order;
- orderings chosen to avoid false sharing or to align 64-bit atomics.
