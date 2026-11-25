#include <stdio.h>
#include <unistd.h>

int main(void) {
    char gate;
    printf("before %d\n", getpid());
    fflush(stdout);
    if (read(STDIN_FILENO, &gate, 1) != 1 || setsid() == -1) return 1;
    printf("escaped %d\n", getpid());
    fflush(stdout);
    return read(STDIN_FILENO, &gate, 1) == 1 ? 0 : 1;
}
