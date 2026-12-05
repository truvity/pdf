package chromium

// LambdaFlags are the extra browser flags a Lambda-like runtime needs: no
// zygote, one process (Lambda has no user namespaces and a tiny process
// table), software GL. They are added on top of NoSandbox, which the
// configuration switches on when it detects Lambda.
//
// Not yet verified on a real Lambda (see docs/packaging.md).
var LambdaFlags = []string{
	"--no-zygote",
	"--single-process",
	"--use-gl=angle",
	"--use-angle=swiftshader",
}
