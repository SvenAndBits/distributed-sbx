#include <stdio.h>
#include <stdlib.h>
#include <sys/types.h>
#include <unistd.h>

int main(void) {
	pid_t child = fork();
	if (child < 0) return 1;
	if (child == 0) {
		if (setsid() < 0) _exit(2);
		printf("escaped %d\n", getpid());
		fflush(stdout);
	}
	for (;;) pause();
}
