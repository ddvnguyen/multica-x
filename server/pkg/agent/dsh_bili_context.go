package agent

// dshBiliContextArg is the opt-in the dsh-multica-runtime bridge accepts
// alongside --stdio: a run launched with it records bili (billion-context)
// on for the new session it creates. It is the only custom_arg this backend
// forwards — the bridge rejects unknown launch flags, so passing anything
// else through would break the stdio protocol.
const dshBiliContextArg = "--bili-context"

// dshBiliContextEnabled reports whether custom args ask for bili on. Only
// the canonical flag and its explicit =true form count (after
// shell-unquoting); =false or any other value means off, and near-miss
// flags such as --bili-contextual never count.
func dshBiliContextEnabled(customArgs []string) bool {
	for _, arg := range customArgs {
		flag := unshellQuoteArg(arg)
		if flag == dshBiliContextArg || flag == dshBiliContextArg+"=true" {
			return true
		}
	}
	return false
}

// dshLaunchArgsFor builds the launch argv for an execute run, forwarding
// --bili-context when the run's custom_args carry it.
func dshLaunchArgsFor(opts ExecOptions) []string {
	args := dshLaunchArgs()
	if dshBiliContextEnabled(opts.CustomArgs) {
		args = append(args, dshBiliContextArg)
	}
	return args
}
