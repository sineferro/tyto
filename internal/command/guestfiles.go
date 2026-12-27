// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"context"
	"errors"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/commands"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/start/admission"
	"github.com/sineferro/roost/yamlfile"
	"github.com/sineferro/tyto/internal/guestfile"
	"github.com/sineferro/tyto/internal/roostcheck"
)

const deviceLong = `Print the file by which cuckoo serves a part of the machine, such as a GPU, as a device that a guest's PCI bus
lists and that does nothing: its kind ListedDevice. The part is one of the platform's hardware.yaml that a function of the
platform's PCI layout names, at the bundle given and of the computer that the BMC powers.

  from the roost   the part's name; the ids, the class, the subsystem, the revision, the best link and the trained link of its
                   function; and with --machine the serial number that the part has in that machine
  from --with      whatever else the file may hold, as pci.memory and vpd, which no roost has. The best link, pci.maxLink, is
                   required, and comes from here where the layout does not say it

A subsystem or a revision that the layout does not say is left out, and so is a trained link that was down when it was listed.
Of a part with several functions the file is of the one with the lowest address that is no bridge, as such a device has one
function, and says how many are left out.

--with names a YAML file with members as the file is to have them. They are put in as they are written. One that comes from
the roost is refused there.

The platform is started as tyto serve starts it, without a listener, and refused as serve refuses it.`

const gpusLong = `Print the file by which owlet shows a guest the GPUs of the machine through NVML: its kind GPUs. The GPUs are
the parts of the kind gpu in the platform's hardware.yaml, 1 to 8, in the order of their PCI addresses, as in NVML; those that the
PCI layout does not have come last, by their names.

  from the roost   the GPUs; the keys of the state port for their UUID, serial number, part number, fabric GUID, power state and
                   health, each where the port of this platform tells it of one of them; those of the temperature, the power and
                   the module, by the kind of a signal of the GPUs, and of the slot and the tray, by that of a signal of the
                   GPUs, of a part that carries them all or of the chassis, each where one signal alone fits; the faults of a
                   lost GPU; and as the NVLinks of a GPU the parts with a link that name it as their board, by the numbers at
                   the end of their names
  from --with      the member mokka, which says what NVML has of the product, as its memory and its driver: required, with its
                   version and system.driver_version. And the keys that the roost does not settle: that of the serial number of
                   the chassis, and of each fact above that no signal has the kind of, or several

--with names a YAML file with members as the file is to have them. They are put in as they are written. One that comes from
the roost is refused there, and so is a key that the state port of this platform cannot tell. A comment at the top lists the
signals that fit a key which is not in the file, and those of the GPUs that have no kind and that no key names. The far end of a
link is not in the file, as no roost has it.

The platform is started as tyto serve starts it, without a listener, and refused as serve refuses it.`

var guestFileExits = []exit.Row{
	{Kind: exit.OK, Words: "done"},
	{Kind: exit.Usage, Words: "usage error: a bad flag, a part that the platform does not have, a directory that cannot be\n" +
		"used, or a file of --with that cannot be read or put in"},
	{Kind: exit.Policy, Words: "the roost or the start is refused, or the roost and --with lack what the file needs"},
	{Kind: exit.Internal, Words: "internal error"},
}

var (
	platformFlag = config.Flag{Name: "platform", Help: "the platform tree; required"}
	bundleFlag   = config.Flag{Name: "bundle", Help: "the bundle of the tree; the tree's only one, by default"}
)

var deviceFlags = []config.Flag{
	commands.RoostFlag, platformFlag, bundleFlag,
	{Name: "part", Help: "the part, a component of the platform's hardware.yaml; required"},
	{Name: "machine", Help: "the machine of the roost whose serial number of the part is written; without it none is"},
	{Name: "with", Type: "FILE", Help: "a YAML file of what the roost does not say"},
}

var gpusFlags = []config.Flag{
	commands.RoostFlag, platformFlag, bundleFlag,
	{Name: "with", Type: "FILE", Help: "a YAML file of what the roost does not say, at least mokka; required"},
}

func deviceTool() cli.Tool {
	return cli.Tool{Use: "device", Short: "Print cuckoo's file of a part that a guest lists", Long: deviceLong,
		Exits: guestFileExits, Flags: deviceFlags,
		Run: guestFile(deviceFlags, []string{"platform", "part"},
			func(m *guestfile.Machine, eff config.Effective, given []byte) ([]byte, error) {
				return guestfile.Device(m, eff["part"].Val, eff["machine"].Val != "", given)
			})}
}

func gpusTool() cli.Tool {
	return cli.Tool{Use: "gpus", Short: "Print owlet's file of the GPUs of a machine", Long: gpusLong,
		Exits: guestFileExits, Flags: gpusFlags,
		Run: guestFile(gpusFlags, []string{"platform", "with"},
			func(m *guestfile.Machine, _ config.Effective, given []byte) ([]byte, error) {
				return guestfile.GPUs(m, given)
			})}
}

// guestFile runs a command that prints the file that made makes of the platform that the flags name.
func guestFile(flags []config.Flag, required []string,
	made func(*guestfile.Machine, config.Effective, []byte) ([]byte, error)) func(context.Context, config.Env, map[string]string,
	[]string) error {
	return func(_ context.Context, env config.Env, set map[string]string, _ []string) error {
		eff, err := commands.RoostSettings(env, flags, set, nil)
		if err != nil {
			return err
		}
		for _, name := range required {
			if eff[name].Val == "" {
				return exit.Usagef("--%s and --%s are required", required[0], required[1])
			}
		}
		var given []byte
		if path := eff["with"].Val; path != "" {
			if given, err = yamlfile.ReadFile(path, guestfile.MaxGiven); err != nil {
				return exit.Usagef("--with: the file %v", err)
			}
		}
		r, err := roostdir.Open(eff["roost"].Val)
		if err != nil {
			return roostExit(err)
		}
		defer r.Close()
		req := admission.Request{Platform: eff["platform"].Val, Bundle: eff["bundle"].Val}
		if machine := eff["machine"].Val; machine != "" {
			req.Capture = &admission.Capture{Machine: machine}
		}
		m, err := roostcheck.Guest(r, req)
		if err != nil {
			return roostExit(err)
		}
		file, err := made(m, eff, given)
		switch {
		case errors.Is(err, guestfile.ErrPart):
			return exit.Usagef("--part names %v", err)
		case errors.Is(err, guestfile.ErrGiven):
			return exit.Usagef("--with: %v", err)
		case errors.Is(err, guestfile.ErrRoost):
			return &exit.Error{Kind: exit.Policy, Err: err}
		case err != nil:
			return &exit.Error{Kind: exit.Internal, Err: err}
		}
		out := cli.NewOutput(env.Stdout)
		_, _ = out.Write(file)
		return out.Or(nil)
	}
}
