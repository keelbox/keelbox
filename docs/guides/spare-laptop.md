# Use a spare laptop

The spare laptop runs the agents. Your usual computer connects to it over your home network. You can close your usual computer and leave the agents running.

## Install Ubuntu on the spare laptop

Back up anything you want to keep. Installing over the whole disk erases it. Plug in the charger and connect the laptop to your router with a network cable.

Follow [Ubuntu's installation guide](https://ubuntu.com/server/docs/tutorial/basic-installation/) to make a USB stick and install Ubuntu Server 24.04 or 26.04. Write down the username you choose. On the SSH screen, select **Install OpenSSH server**. SSH lets your other computer open a terminal on the laptop.

Restart, remove the USB stick when asked and log in. Type [`hostname -I`](https://manpages.ubuntu.com/manpages/noble/man1/hostname.1.html) with a capital I. Note the address that looks like `192.168.1.20`.

## Leave the lid open

[Closing the lid can put Ubuntu to sleep](https://manpages.ubuntu.com/manpages/noble/man5/logind.conf.5.html). Keep it open during setup. Afterwards, you can [turn off sleep](machine-in-use.md#a-machine-at-home) before closing it.

## Start setup from your usual computer

On a Mac or Linux computer on the same network, open a terminal and run this line.

```sh
curl -fsSL https://get.keelbox.dev | sh -s -- up --provider ssh
```

Enter the spare laptop's address. Choose **another account** and enter the username you wrote down. Follow [the connection steps](adopting-a-box.md#a-server-you-reach-over-ssh) to check the laptop's identity and add your key. Read **Review** before you agree to the changes.

## If you already use an SSH key to log in

You can also start setup on the spare laptop itself. Run this line there and choose [**This machine**](machine-in-use.md#this-machine). Keep the terminal open until you can log in as `admin` from your usual computer.

```sh
curl -fsSL https://get.keelbox.dev | sh -s -- up
```
